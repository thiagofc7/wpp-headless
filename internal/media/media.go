package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultMaxAge        = 7 * 24 * time.Hour
	DefaultMaxBytes      = int64(300 * 1024 * 1024)
	MaxThumbDim          = 320
	WaveformBars         = 64
	DefaultFFmpegTimeout = 2 * time.Minute
	maxWaveformPCMBytes  = 32 * 1024 * 1024 // ~68 min @ 4kHz s16le mono
)

// MediaCacheDir returns filepath.Join(dataDir, ".cache", "midia") and ensures
// both ".cache" and ".cache/midia" exist with restrictive 0700 permissions.
// Keeping transient downloaded media under ".cache/midia" inside dataDir keeps
// it encrypted inside LUKS2 while automatically excluded from restic backups
// via the "**/.cache" rule.
func MediaCacheDir(dataDir string) string {
	cacheParent := filepath.Join(dataDir, ".cache")
	dir := filepath.Join(cacheParent, "midia")
	if dataDir != "" {
		_ = os.MkdirAll(dir, 0o700)
		_ = os.Chmod(cacheParent, 0o700)
		_ = os.Chmod(dir, 0o700)
	}
	return dir
}

type pruneEntry struct {
	path    string
	size    int64
	modTime time.Time
}

// PruneOld deletes cached files in dir older than maxAge (if > 0) and then
// deletes the oldest remaining files until total disk usage is <= maxBytes
// (if > 0). Empty subdirectories inside dir are also removed.
func PruneOld(dir string, maxAge time.Duration, maxBytes int64) (removed int, freedBytes int64, err error) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0, nil
	}
	info, statErr := os.Stat(dir)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, statErr
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("caminho de mídia não é um diretório: %s", dir)
	}

	var files []pruneEntry
	var subdirs []string
	cleanRoot := filepath.Clean(dir)

	walkErr := filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if path == cleanRoot {
			return nil
		}
		if d.IsDir() {
			subdirs = append(subdirs, path)
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil || !fi.Mode().IsRegular() {
			return nil
		}
		files = append(files, pruneEntry{
			path:    path,
			size:    fi.Size(),
			modTime: fi.ModTime(),
		})
		return nil
	})
	if walkErr != nil {
		return 0, 0, walkErr
	}

	now := time.Now()
	kept := make([]pruneEntry, 0, len(files))
	var totalBytes int64

	for _, f := range files {
		if maxAge > 0 && now.Sub(f.modTime) > maxAge {
			if rerr := os.Remove(f.path); rerr == nil || errors.Is(rerr, os.ErrNotExist) {
				removed++
				freedBytes += f.size
			}
			continue
		}
		kept = append(kept, f)
		totalBytes += f.size
	}

	if maxBytes > 0 && totalBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].path < kept[j].path
		})
		for _, f := range kept {
			if totalBytes <= maxBytes {
				break
			}
			if rerr := os.Remove(f.path); rerr == nil || errors.Is(rerr, os.ErrNotExist) {
				removed++
				freedBytes += f.size
				totalBytes -= f.size
			}
		}
	}

	// Clean up empty subdirectories deepest-first (never removes cleanRoot).
	sort.Slice(subdirs, func(i, j int) bool {
		return len(subdirs[i]) > len(subdirs[j])
	})
	for _, sd := range subdirs {
		entries, rerr := os.ReadDir(sd)
		if rerr == nil && len(entries) == 0 {
			_ = os.Remove(sd)
		}
	}

	return removed, freedBytes, nil
}

// SaveBytes writes media data atomically inside dir using a sanitized filename
// derived from msgID, origFilename, and mimeType, with 0700 dir / 0600 file perms.
func SaveBytes(dir, msgID, mimeType, origFilename string, data []byte) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("diretório de destino vazio")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("criar diretório de mídia: %w", err)
	}
	_ = os.Chmod(dir, 0o700)

	safeID := sanitizeToken(msgID, 80)
	if safeID == "" {
		sum := sha256.Sum256(data)
		safeID = "midia_" + hex.EncodeToString(sum[:8])
	}

	ext := inferExtension(mimeType, origFilename, data)
	stem := sanitizeOrigStem(origFilename, 48)

	filename := safeID + ext
	if stem != "" && !strings.EqualFold(stem, safeID) {
		filename = safeID + "_" + stem + ext
	}

	cleanDir := filepath.Clean(dir)
	targetPath := filepath.Join(cleanDir, filename)
	if filepath.Dir(targetPath) != cleanDir {
		return "", errors.New("nome de arquivo inválido fora do diretório de mídia")
	}

	tmp, err := os.CreateTemp(cleanDir, ".tmp-*")
	if err != nil {
		return "", fmt.Errorf("criar arquivo temporário: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("ajustar permissão temporária: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("gravar mídia: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("fechar mídia: %w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return "", fmt.Errorf("mover mídia para destino final: %w", err)
	}
	cleanupTmp = false
	_ = os.Chmod(targetPath, 0o600)
	return targetPath, nil
}

// ConvertToPTT converts any audio (or media with an audio track) into a
// WhatsApp-native OGG Opus voice note (mono, 48kHz, 32kbps), probes exact
// duration via ffprobe, and computes a 64-byte amplitude waveform (0..100).
func ConvertToPTT(ctx context.Context, inputPath string) (oggBytes []byte, durationSec uint32, waveform []byte, err error) {
	if strings.TrimSpace(inputPath) == "" {
		return nil, 0, nil, errors.New("caminho de áudio vazio")
	}
	fi, statErr := os.Stat(inputPath)
	if statErr != nil {
		return nil, 0, nil, fmt.Errorf("arquivo de áudio inacessível: %w", statErr)
	}
	if fi.IsDir() || fi.Size() == 0 {
		return nil, 0, nil, errors.New("arquivo de áudio vazio ou inválido")
	}

	ffmpegBin, err := findTool("ffmpeg")
	if err != nil {
		return nil, 0, nil, err
	}
	ffprobeBin, err := findTool("ffprobe")
	if err != nil {
		return nil, 0, nil, err
	}

	runCtx, cancel := ensureTimeout(ctx, DefaultFFmpegTimeout)
	defer cancel()

	tmpFile, err := os.CreateTemp("", "wpp-ptt-*.ogg")
	if err != nil {
		return nil, 0, nil, fmt.Errorf("criar arquivo temporário OGG: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Chmod(0o600)
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	var convErr bytes.Buffer
	convCmd := exec.CommandContext(
		runCtx,
		ffmpegBin,
		"-y", "-nostdin", "-v", "error",
		"-i", inputPath,
		"-vn",
		"-ac", "1",
		"-ar", "48000",
		"-c:a", "libopus",
		"-b:a", "32k",
		"-application", "voip",
		"-f", "ogg",
		tmpPath,
	)
	convCmd.Stderr = &convErr
	if err := convCmd.Run(); err != nil {
		return nil, 0, nil, fmt.Errorf("ffmpeg conversão PTT falhou: %w (%s)", err, strings.TrimSpace(convErr.String()))
	}

	oggBytes, err = os.ReadFile(tmpPath)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("ler OGG convertido: %w", err)
	}
	if len(oggBytes) == 0 {
		return nil, 0, nil, errors.New("arquivo OGG convertido está vazio")
	}

	durFloat, err := probeDuration(runCtx, ffprobeBin, tmpPath)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("ffprobe duração PTT: %w", err)
	}
	if durFloat > 0 {
		sec := uint32(math.Round(durFloat))
		if sec == 0 {
			sec = 1
		}
		durationSec = sec
	}

	pcm, err := extractMonoPCM(runCtx, ffmpegBin, tmpPath)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("extrair PCM para waveform: %w", err)
	}
	waveform = ComputeWaveformFromPCM(pcm)
	return oggBytes, durationSec, waveform, nil
}

// ConvertAudioFormat converts a downloaded audio (or video with audio) file
// locally via ffmpeg to "mp3" or "wav", writing next to inPath with 0600 perms.
func ConvertAudioFormat(ctx context.Context, inPath, targetFmt string) (outPath string, mimeType string, err error) {
	if strings.TrimSpace(inPath) == "" {
		return "", "", errors.New("caminho de entrada vazio")
	}
	fi, statErr := os.Stat(inPath)
	if statErr != nil {
		return "", "", fmt.Errorf("arquivo de áudio inacessível: %w", statErr)
	}
	if fi.IsDir() || fi.Size() == 0 {
		return "", "", errors.New("arquivo de áudio vazio ou inválido")
	}

	fmtNorm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(targetFmt), "."))
	var ext string
	var codecArgs []string
	switch fmtNorm {
	case "mp3":
		ext = ".mp3"
		mimeType = "audio/mpeg"
		codecArgs = []string{"-vn", "-c:a", "libmp3lame", "-q:a", "4", "-f", "mp3"}
	case "wav":
		ext = ".wav"
		mimeType = "audio/wav"
		codecArgs = []string{"-vn", "-c:a", "pcm_s16le", "-f", "wav"}
	default:
		return "", "", fmt.Errorf("formato de áudio não suportado: %q (use mp3 ou wav)", targetFmt)
	}

	if strings.EqualFold(filepath.Ext(inPath), ext) {
		return inPath, mimeType, nil
	}

	ffmpegBin, err := findTool("ffmpeg")
	if err != nil {
		return "", "", err
	}

	dir := filepath.Dir(inPath)
	base := strings.TrimSuffix(filepath.Base(inPath), filepath.Ext(inPath))
	if base == "" {
		base = "audio"
	}
	outPath = filepath.Join(dir, base+ext)

	tmp, err := os.CreateTemp(dir, ".tmp-conv-*"+ext)
	if err != nil {
		return "", "", fmt.Errorf("criar temporário para conversão: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Chmod(0o600)
	_ = tmp.Close()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	runCtx, cancel := ensureTimeout(ctx, DefaultFFmpegTimeout)
	defer cancel()

	args := []string{"-y", "-nostdin", "-v", "error", "-i", inPath}
	args = append(args, codecArgs...)
	args = append(args, tmpPath)

	var stderr bytes.Buffer
	cmd := exec.CommandContext(runCtx, ffmpegBin, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("ffmpeg conversão para %s falhou: %w (%s)", fmtNorm, err, strings.TrimSpace(stderr.String()))
	}

	if outInfo, serr := os.Stat(tmpPath); serr != nil || outInfo.Size() == 0 {
		return "", "", fmt.Errorf("arquivo convertido para %s está vazio", fmtNorm)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		return "", "", fmt.Errorf("mover áudio convertido: %w", err)
	}
	cleanupTmp = false
	_ = os.Chmod(outPath, 0o600)
	return outPath, mimeType, nil
}

// ComputeWaveformFromPCM turns raw mono signed 16-bit little-endian PCM bytes
// into a 64-byte WhatsApp waveform where every value is in [0, 100].
func ComputeWaveformFromPCM(pcm []byte) []byte {
	wf := make([]byte, WaveformBars)
	totalSamples := len(pcm) / 2
	if totalSamples == 0 {
		return wf
	}

	rmsVals := make([]float64, WaveformBars)
	maxRMS := 0.0

	for i := 0; i < WaveformBars; i++ {
		start := (i * totalSamples) / WaveformBars
		end := ((i + 1) * totalSamples) / WaveformBars
		if end <= start {
			if start >= totalSamples {
				continue
			}
			end = start + 1
		}
		if end > totalSamples {
			end = totalSamples
		}

		var sumSq float64
		count := end - start
		for s := start; s < end; s++ {
			off := s * 2
			sample := int16(binary.LittleEndian.Uint16(pcm[off : off+2]))
			norm := float64(sample) / 32768.0
			sumSq += norm * norm
		}
		rms := math.Sqrt(sumSq / float64(count))
		rmsVals[i] = rms
		if rms > maxRMS {
			maxRMS = rms
		}
	}

	if maxRMS < 1e-4 {
		return wf
	}

	scale := maxRMS
	if scale < 0.01 {
		scale = 0.01
	}

	for i, rms := range rmsVals {
		v := math.Round((rms / scale) * 100.0)
		if v < 0 {
			v = 0
		}
		if v > 100 {
			v = 100
		}
		wf[i] = byte(v)
	}
	return wf
}

type ffprobeOutput struct {
	Streams []struct {
		CodecType    string            `json:"codec_type"`
		Width        int               `json:"width"`
		Height       int               `json:"height"`
		Duration     string            `json:"duration"`
		Tags         map[string]string `json:"tags"`
		SideDataList []struct {
			Rotation *float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// ProbeVideo extracts video dimensions (accounting for rotation metadata),
// duration in seconds, and a <= 320px JPEG thumbnail via ffprobe/ffmpeg.
func ProbeVideo(ctx context.Context, path string) (width, height, durationSec uint32, jpegThumb []byte, err error) {
	if strings.TrimSpace(path) == "" {
		return 0, 0, 0, nil, errors.New("caminho de vídeo vazio")
	}
	ffprobeBin, err := findTool("ffprobe")
	if err != nil {
		return 0, 0, 0, nil, err
	}
	ffmpegBin, err := findTool("ffmpeg")
	if err != nil {
		return 0, 0, 0, nil, err
	}

	runCtx, cancel := ensureTimeout(ctx, DefaultFFmpegTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	probeCmd := exec.CommandContext(
		runCtx,
		ffprobeBin,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	probeCmd.Stdout = &stdout
	probeCmd.Stderr = &stderr
	if err := probeCmd.Run(); err != nil {
		return 0, 0, 0, nil, fmt.Errorf("ffprobe vídeo falhou: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var info ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		return 0, 0, 0, nil, fmt.Errorf("decodificar saída ffprobe: %w", err)
	}

	var durFloat float64
	if info.Format.Duration != "" {
		durFloat, _ = strconv.ParseFloat(strings.TrimSpace(info.Format.Duration), 64)
	}

	for _, st := range info.Streams {
		if st.CodecType != "video" {
			continue
		}
		w, h := st.Width, st.Height
		if isQuarterTurnRotated(st.Tags, st.SideDataList) {
			w, h = h, w
		}
		if w > 0 {
			width = uint32(w)
		}
		if h > 0 {
			height = uint32(h)
		}
		if durFloat <= 0 && st.Duration != "" {
			durFloat, _ = strconv.ParseFloat(strings.TrimSpace(st.Duration), 64)
		}
		break
	}

	if durFloat > 0 {
		sec := uint32(math.Round(durFloat))
		if sec == 0 {
			sec = 1
		}
		durationSec = sec
	}

	seekSec := 0.0
	if durFloat >= 2.0 {
		seekSec = math.Min(1.0, durFloat*0.1)
	}
	thumb, terr := extractThumbJPEG(runCtx, ffmpegBin, path, seekSec)
	if (terr != nil || len(thumb) == 0) && seekSec > 0 {
		thumb, terr = extractThumbJPEG(runCtx, ffmpegBin, path, 0)
	}
	if terr == nil && len(thumb) >= 2 && thumb[0] == 0xFF && thumb[1] == 0xD8 {
		jpegThumb = thumb
	}

	return width, height, durationSec, jpegThumb, nil
}

// ProbeImage decodes image dimensions and generates a <= 320px JPEG thumbnail.
// Uses pure Go stdlib for PNG/JPEG/GIF and falls back to ffprobe/ffmpeg for
// formats like WebP or HEIC.
func ProbeImage(data []byte) (width, height uint32, jpegThumb []byte, err error) {
	if len(data) == 0 {
		return 0, 0, nil, errors.New("dados da imagem vazios")
	}

	if img, _, decErr := image.Decode(bytes.NewReader(data)); decErr == nil {
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w <= 0 || h <= 0 {
			return 0, 0, nil, errors.New("dimensões de imagem inválidas")
		}
		thumbImg := resizeToFitWhiteBG(img, MaxThumbDim)
		var buf bytes.Buffer
		if encErr := jpeg.Encode(&buf, thumbImg, &jpeg.Options{Quality: 75}); encErr != nil {
			return uint32(w), uint32(h), nil, fmt.Errorf("codificar miniatura JPEG: %w", encErr)
		}
		return uint32(w), uint32(h), buf.Bytes(), nil
	}

	// Fallback for WebP/HEIC/etc. via local ffprobe + ffmpeg
	return probeImageFFmpegFallback(data)
}

func probeImageFFmpegFallback(data []byte) (width, height uint32, jpegThumb []byte, err error) {
	ffprobeBin, err := findTool("ffprobe")
	if err != nil {
		return 0, 0, nil, fmt.Errorf("formato de imagem não suportado pelo stdlib e %w", err)
	}
	ffmpegBin, err := findTool("ffmpeg")
	if err != nil {
		return 0, 0, nil, fmt.Errorf("formato de imagem não suportado pelo stdlib e %w", err)
	}

	tmp, err := os.CreateTemp("", "wpp-img-*")
	if err != nil {
		return 0, 0, nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_ = tmp.Chmod(0o600)
	if _, werr := tmp.Write(data); werr != nil {
		_ = tmp.Close()
		return 0, 0, nil, werr
	}
	if cerr := tmp.Close(); cerr != nil {
		return 0, 0, nil, cerr
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var stdout, stderr bytes.Buffer
	probeCmd := exec.CommandContext(
		ctx,
		ffprobeBin,
		"-v", "error",
		"-print_format", "json",
		"-show_streams",
		tmpPath,
	)
	probeCmd.Stdout = &stdout
	probeCmd.Stderr = &stderr
	if err := probeCmd.Run(); err != nil {
		return 0, 0, nil, fmt.Errorf("ffprobe imagem falhou: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var info ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &info); err != nil {
		return 0, 0, nil, fmt.Errorf("decodificar ffprobe imagem: %w", err)
	}
	for _, st := range info.Streams {
		if st.Width > 0 && st.Height > 0 {
			w, h := st.Width, st.Height
			if isQuarterTurnRotated(st.Tags, st.SideDataList) {
				w, h = h, w
			}
			width = uint32(w)
			height = uint32(h)
			break
		}
	}
	if width == 0 || height == 0 {
		return 0, 0, nil, errors.New("não foi possível determinar dimensões da imagem")
	}

	thumb, err := extractThumbJPEG(ctx, ffmpegBin, tmpPath, 0)
	if err != nil {
		return width, height, nil, fmt.Errorf("gerar miniatura JPEG via ffmpeg: %w", err)
	}
	return width, height, thumb, nil
}

// --- Internal helpers ---

func ensureTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		return context.WithTimeout(context.Background(), d)
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func findTool(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, candidate := range []string{
		filepath.Join("/usr/bin", name),
		filepath.Join("/usr/local/bin", name),
		filepath.Join("/opt/homebrew/bin", name),
	} {
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("ferramenta local %q não encontrada no PATH", name)
}

func probeDuration(ctx context.Context, ffprobeBin, path string) (float64, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(
		ctx,
		ffprobeBin,
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	raw := strings.TrimSpace(stdout.String())
	if raw == "" || strings.EqualFold(raw, "N/A") {
		return 0, nil
	}
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, nil
	}
	return val, nil
}

func extractMonoPCM(ctx context.Context, ffmpegBin, path string) ([]byte, error) {
	cmd := exec.CommandContext(
		ctx,
		ffmpegBin,
		"-nostdin", "-v", "error",
		"-i", path,
		"-vn",
		"-ac", "1",
		"-ar", "4000",
		"-f", "s16le",
		"-",
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pcm, readErr := io.ReadAll(io.LimitReader(stdoutPipe, maxWaveformPCMBytes))
	_, _ = io.Copy(io.Discard, stdoutPipe)
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if waitErr != nil && len(pcm) == 0 {
		return nil, fmt.Errorf("%w (%s)", waitErr, strings.TrimSpace(stderr.String()))
	}
	return pcm, nil
}

func extractThumbJPEG(ctx context.Context, ffmpegBin, path string, seekSec float64) ([]byte, error) {
	args := []string{"-nostdin", "-v", "error"}
	if seekSec > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", seekSec))
	}
	args = append(args,
		"-i", path,
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", MaxThumbDim, MaxThumbDim),
		"-q:v", "6",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-",
	)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func isQuarterTurnRotated(tags map[string]string, sideData []struct {
	Rotation *float64 `json:"rotation"`
}) bool {
	if tags != nil {
		if rotStr, ok := tags["rotate"]; ok {
			if v, err := strconv.ParseFloat(strings.TrimSpace(rotStr), 64); err == nil {
				if int(math.Abs(math.Round(v)))%180 == 90 {
					return true
				}
			}
		}
	}
	for _, sd := range sideData {
		if sd.Rotation != nil {
			if int(math.Abs(math.Round(*sd.Rotation)))%180 == 90 {
				return true
			}
		}
	}
	return false
}

// resizeToFitWhiteBG resizes img to fit inside maxDim x maxDim preserving
// aspect ratio and composites alpha channels onto a white background.
func resizeToFitWhiteBG(src image.Image, maxDim int) *image.RGBA {
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dstW, dstH := srcW, srcH
	if srcW > maxDim || srcH > maxDim {
		if srcW >= srcH {
			dstW = maxDim
			dstH = int(math.Round(float64(srcH) * float64(maxDim) / float64(srcW)))
		} else {
			dstH = maxDim
			dstW = int(math.Round(float64(srcW) * float64(maxDim) / float64(srcH)))
		}
		if dstW < 1 {
			dstW = 1
		}
		if dstH < 1 {
			dstH = 1
		}
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if dstW == srcW && dstH == srcH {
		for y := 0; y < dstH; y++ {
			for x := 0; x < dstW; x++ {
				dst.SetRGBA(x, y, flattenOverWhite(src.At(b.Min.X+x, b.Min.Y+y)))
			}
		}
		return dst
	}

	// Area/box average downsampling for crisp thumbnails without aliasing.
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	for y := 0; y < dstH; y++ {
		sy0 := int(math.Floor(float64(y) * scaleY))
		sy1 := int(math.Ceil(float64(y+1) * scaleY))
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > srcH {
			sy1 = srcH
		}
		for x := 0; x < dstW; x++ {
			sx0 := int(math.Floor(float64(x) * scaleX))
			sx1 := int(math.Ceil(float64(x+1) * scaleX))
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > srcW {
				sx1 = srcW
			}
			var sumR, sumG, sumB, count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					c := flattenOverWhite(src.At(b.Min.X+sx, b.Min.Y+sy))
					sumR += uint64(c.R)
					sumG += uint64(c.G)
					sumB += uint64(c.B)
					count++
				}
			}
			if count == 0 {
				count = 1
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: uint8(sumR / count),
				G: uint8(sumG / count),
				B: uint8(sumB / count),
				A: 255,
			})
		}
	}
	return dst
}

func flattenOverWhite(c color.Color) color.RGBA {
	r, g, b, a := c.RGBA()
	invA := uint32(0xFFFF) - a
	outR := r + invA
	outG := g + invA
	outB := b + invA
	if outR > 0xFFFF {
		outR = 0xFFFF
	}
	if outG > 0xFFFF {
		outG = 0xFFFF
	}
	if outB > 0xFFFF {
		outB = 0xFFFF
	}
	return color.RGBA{
		R: uint8(outR >> 8),
		G: uint8(outG >> 8),
		B: uint8(outB >> 8),
		A: 255,
	}
}

func sanitizeToken(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "_-")
	if maxLen > 0 && len(out) > maxLen {
		out = out[:maxLen]
		out = strings.Trim(out, "_-")
	}
	return out
}

func sanitizeOrigStem(origFilename string, maxLen int) string {
	origFilename = strings.TrimSpace(origFilename)
	if origFilename == "" {
		return ""
	}
	origFilename = strings.ReplaceAll(origFilename, "\\", "/")
	base := filepath.Base(origFilename)
	if base == "." || base == "/" || base == ".." {
		return ""
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return sanitizeToken(stem, maxLen)
}

var mimeToExt = map[string]string{
	"image/jpeg":      ".jpg",
	"image/jpg":       ".jpg",
	"image/png":       ".png",
	"image/webp":      ".webp",
	"image/gif":       ".gif",
	"image/heic":      ".heic",
	"image/heif":      ".heif",
	"audio/ogg":       ".ogg",
	"audio/opus":      ".opus",
	"audio/mpeg":      ".mp3",
	"audio/mp3":       ".mp3",
	"audio/mp4":       ".m4a",
	"audio/m4a":       ".m4a",
	"audio/x-m4a":     ".m4a",
	"audio/aac":       ".aac",
	"audio/wav":       ".wav",
	"audio/x-wav":     ".wav",
	"audio/wave":      ".wav",
	"audio/amr":       ".amr",
	"audio/webm":      ".webm",
	"video/mp4":       ".mp4",
	"video/quicktime": ".mov",
	"video/webm":      ".webm",
	"video/3gpp":      ".3gp",
	"video/x-matroska": ".mkv",
	"application/pdf": ".pdf",
	"application/zip": ".zip",
	"application/msword": ".doc",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": ".docx",
	"application/vnd.ms-excel": ".xls",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": ".xlsx",
	"application/vnd.ms-powerpoint": ".ppt",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"text/plain":       ".txt",
	"text/csv":         ".csv",
	"text/vcard":       ".vcf",
	"text/x-vcard":     ".vcf",
	"application/json": ".json",
}

func inferExtension(mimeType, origFilename string, data []byte) string {
	if ext := safeExtFromFilename(origFilename); ext != "" {
		return ext
	}
	if ext := extFromMime(mimeType); ext != "" {
		return ext
	}
	if len(data) > 0 {
		detected := http.DetectContentType(data)
		if ext := extFromMime(detected); ext != "" {
			return ext
		}
	}
	return ".bin"
}

func safeExtFromFilename(origFilename string) string {
	origFilename = strings.TrimSpace(origFilename)
	if origFilename == "" {
		return ""
	}
	origFilename = strings.ReplaceAll(origFilename, "\\", "/")
	base := filepath.Base(origFilename)
	ext := strings.ToLower(filepath.Ext(base))
	if len(ext) < 2 || len(ext) > 10 || ext[0] != '.' {
		return ""
	}
	for _, r := range ext[1:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return ext
}

func extFromMime(mimeType string) string {
	base := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.IndexByte(base, ';'); idx >= 0 {
		base = strings.TrimSpace(base[:idx])
	}
	if base == "" || base == "application/octet-stream" {
		return ""
	}
	if ext, ok := mimeToExt[base]; ok {
		return ext
	}
	if exts, err := mime.ExtensionsByType(base); err == nil && len(exts) > 0 {
		for _, e := range exts {
			if clean := safeExtFromFilename("file" + e); clean != "" {
				return clean
			}
		}
	}
	return ""
}
