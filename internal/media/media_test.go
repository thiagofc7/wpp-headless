package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMediaCacheDirPermissions(t *testing.T) {
	tmp := t.TempDir()
	dir := MediaCacheDir(tmp)
	want := filepath.Join(tmp, ".cache", "midia")
	if dir != want {
		t.Fatalf("MediaCacheDir = %q, want %q", dir, want)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat MediaCacheDir: %v", err)
	}
	if !fi.IsDir() {
		t.Fatalf("expected directory at %q", dir)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("MediaCacheDir perm = %o, want 0700", fi.Mode().Perm())
	}
	parentFi, err := os.Stat(filepath.Join(tmp, ".cache"))
	if err != nil {
		t.Fatalf("stat .cache: %v", err)
	}
	if runtime.GOOS != "windows" && parentFi.Mode().Perm() != 0o700 {
		t.Fatalf(".cache perm = %o, want 0700", parentFi.Mode().Perm())
	}
}

func TestSaveBytesSafeFilenamesAndExtensions(t *testing.T) {
	dir := MediaCacheDir(t.TempDir())

	// 1. Path traversal in msgID and origFilename must be neutralized.
	p1, err := SaveBytes(dir, "../../etc/passwd", "application/pdf", `..\..\..\evil\Relatório Final.PDF`, []byte("%PDF-1.4"))
	if err != nil {
		t.Fatalf("SaveBytes traversal: %v", err)
	}
	if filepath.Dir(p1) != filepath.Clean(dir) {
		t.Fatalf("file escaped dir: %q (dir=%q)", p1, dir)
	}
	if !strings.HasSuffix(p1, ".pdf") {
		t.Fatalf("expected .pdf suffix, got %q", p1)
	}
	if strings.Contains(filepath.Base(p1), "..") || strings.Contains(filepath.Base(p1), "/") {
		t.Fatalf("unsafe filename: %q", filepath.Base(p1))
	}
	if fi, err := os.Stat(p1); err != nil {
		t.Fatalf("stat saved file: %v", err)
	} else if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm = %o, want 0600", fi.Mode().Perm())
	}

	// 2. Mime inference with codec parameter (audio/ogg; codecs=opus)
	p2, err := SaveBytes(dir, "MSG123", "audio/ogg; codecs=opus", "", []byte("OggS"))
	if err != nil {
		t.Fatalf("SaveBytes ogg: %v", err)
	}
	if filepath.Base(p2) != "MSG123.ogg" {
		t.Fatalf("got %q, want MSG123.ogg", filepath.Base(p2))
	}

	// 3. Magic-byte detection when mime & filename are empty (PNG)
	pngData := makeSyntheticPNG(t, 16, 16)
	p3, err := SaveBytes(dir, "", "", "", pngData)
	if err != nil {
		t.Fatalf("SaveBytes png detect: %v", err)
	}
	if !strings.HasPrefix(filepath.Base(p3), "midia_") || !strings.HasSuffix(p3, ".png") {
		t.Fatalf("unexpected fallback png name: %q", filepath.Base(p3))
	}

	// 4. Unknown binary falls back to .bin
	p4, err := SaveBytes(dir, "BIN_1", "application/octet-stream", "", []byte{0x00, 0x01, 0x02, 0x03})
	if err != nil {
		t.Fatalf("SaveBytes bin: %v", err)
	}
	if filepath.Base(p4) != "BIN_1.bin" {
		t.Fatalf("got %q, want BIN_1.bin", filepath.Base(p4))
	}
}

func TestPruneOldByAgeAndSize(t *testing.T) {
	dir := MediaCacheDir(t.TempDir())
	now := time.Now()

	// Create an old file in a subdirectory (should be removed along with empty subdir).
	subDir := filepath.Join(dir, "sub_old")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(subDir, "old.jpg")
	if err := os.WriteFile(oldFile, bytes.Repeat([]byte("a"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-10 * 24 * time.Hour)
	if err := os.Chtimes(oldFile, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Create 3 recent files of 100 bytes each with distinct mtimes.
	f1 := filepath.Join(dir, "f1.bin")
	f2 := filepath.Join(dir, "f2.bin")
	f3 := filepath.Join(dir, "f3.bin")
	for i, f := range []string{f1, f2, f3} {
		if err := os.WriteFile(f, bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-time.Duration(3-i) * time.Hour)
		if err := os.Chtimes(f, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	// Max age 7 days + max bytes 200: should remove oldFile (age) and f1 (size).
	removed, freed, err := PruneOld(dir, 7*24*time.Hour, 200)
	if err != nil {
		t.Fatalf("PruneOld: %v", err)
	}
	if removed != 2 || freed != 200 {
		t.Fatalf("removed=%d freed=%d, want 2 and 200", removed, freed)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected oldFile deleted")
	}
	if _, err := os.Stat(subDir); !os.IsNotExist(err) {
		t.Fatalf("expected empty subDir removed")
	}
	if _, err := os.Stat(f1); !os.IsNotExist(err) {
		t.Fatalf("expected oldest recent file f1 deleted to satisfy maxBytes")
	}
	if _, err := os.Stat(f2); err != nil {
		t.Fatalf("expected f2 kept: %v", err)
	}
	if _, err := os.Stat(f3); err != nil {
		t.Fatalf("expected f3 kept: %v", err)
	}
}

func TestComputeWaveformFromPCM(t *testing.T) {
	// Empty PCM -> 64 zeros
	wfEmpty := ComputeWaveformFromPCM(nil)
	if len(wfEmpty) != WaveformBars {
		t.Fatalf("empty len = %d, want %d", len(wfEmpty), WaveformBars)
	}
	for i, v := range wfEmpty {
		if v != 0 {
			t.Fatalf("empty wf[%d] = %d, want 0", i, v)
		}
	}

	// Silence -> 64 zeros
	silence := make([]byte, 4000*2)
	wfSilence := ComputeWaveformFromPCM(silence)
	for i, v := range wfSilence {
		if v != 0 {
			t.Fatalf("silence wf[%d] = %d, want 0", i, v)
		}
	}

	// Ramp / loud-vs-quiet sine wave
	const totalSamples = 4096
	pcm := make([]byte, totalSamples*2)
	for i := 0; i < totalSamples; i++ {
		amp := 2000.0
		if i >= totalSamples/2 {
			amp = 28000.0
		}
		sample := int16(amp * math.Sin(2*math.Pi*440*float64(i)/4000.0))
		binary.LittleEndian.PutUint16(pcm[i*2:i*2+2], uint16(sample))
	}
	wf := ComputeWaveformFromPCM(pcm)
	if len(wf) != WaveformBars {
		t.Fatalf("len = %d, want %d", len(wf), WaveformBars)
	}
	var maxVal byte
	for i, v := range wf {
		if v > 100 {
			t.Fatalf("wf[%d] = %d exceeds 100", i, v)
		}
		if v > maxVal {
			maxVal = v
		}
	}
	if maxVal != 100 {
		t.Fatalf("max waveform bar = %d, want 100", maxVal)
	}
	if wf[8] >= wf[48] {
		t.Fatalf("expected quiet half wf[8]=%d < loud half wf[48]=%d", wf[8], wf[48])
	}

	// Very short buffer (< 64 samples) must not panic
	shortPCM := make([]byte, 10) // 5 samples
	binary.LittleEndian.PutUint16(shortPCM[0:2], uint16(int16(15000)))
	wfShort := ComputeWaveformFromPCM(shortPCM)
	if len(wfShort) != WaveformBars {
		t.Fatalf("short len = %d, want %d", len(wfShort), WaveformBars)
	}
	for i, v := range wfShort {
		if v > 100 {
			t.Fatalf("short wf[%d] = %d exceeds 100", i, v)
		}
	}
}

func TestProbeImageSyntheticPNG(t *testing.T) {
	// Landscape > 320px
	largePNG := makeSyntheticPNG(t, 800, 400)
	w, h, thumb, err := ProbeImage(largePNG)
	if err != nil {
		t.Fatalf("ProbeImage large: %v", err)
	}
	if w != 800 || h != 400 {
		t.Fatalf("got %dx%d, want 800x400", w, h)
	}
	if len(thumb) == 0 {
		t.Fatalf("expected non-empty JPEG thumbnail")
	}
	thumbImg, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		t.Fatalf("decode JPEG thumb: %v", err)
	}
	tb := thumbImg.Bounds()
	if tb.Dx() != 320 || tb.Dy() != 160 {
		t.Fatalf("thumb size = %dx%d, want 320x160", tb.Dx(), tb.Dy())
	}

	// Portrait > 320px
	portraitPNG := makeSyntheticPNG(t, 400, 800)
	pw, ph, pthumb, err := ProbeImage(portraitPNG)
	if err != nil {
		t.Fatalf("ProbeImage portrait: %v", err)
	}
	if pw != 400 || ph != 800 {
		t.Fatalf("got %dx%d, want 400x800", pw, ph)
	}
	ptImg, err := jpeg.Decode(bytes.NewReader(pthumb))
	if err != nil {
		t.Fatalf("decode portrait JPEG thumb: %v", err)
	}
	if ptImg.Bounds().Dx() != 160 || ptImg.Bounds().Dy() != 320 {
		t.Fatalf("portrait thumb = %dx%d, want 160x320", ptImg.Bounds().Dx(), ptImg.Bounds().Dy())
	}

	// Small image <= 320px keeps exact dimensions
	smallPNG := makeSyntheticPNG(t, 120, 80)
	sw, sh, sthumb, err := ProbeImage(smallPNG)
	if err != nil {
		t.Fatalf("ProbeImage small: %v", err)
	}
	if sw != 120 || sh != 80 {
		t.Fatalf("got %dx%d, want 120x80", sw, sh)
	}
	stImg, err := jpeg.Decode(bytes.NewReader(sthumb))
	if err != nil {
		t.Fatalf("decode small JPEG thumb: %v", err)
	}
	if stImg.Bounds().Dx() != 120 || stImg.Bounds().Dy() != 80 {
		t.Fatalf("small thumb = %dx%d, want 120x80", stImg.Bounds().Dx(), stImg.Bounds().Dy())
	}
}

func TestConvertAudioFormatValidationAndSameExt(t *testing.T) {
	dir := MediaCacheDir(t.TempDir())
	mp3Path := filepath.Join(dir, "voice.mp3")
	if err := os.WriteFile(mp3Path, []byte("ID3dummy"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Same extension short-circuits cleanly without invoking ffmpeg.
	out, mimeType, err := ConvertAudioFormat(context.Background(), mp3Path, "mp3")
	if err != nil {
		t.Fatalf("ConvertAudioFormat same ext: %v", err)
	}
	if out != mp3Path || mimeType != "audio/mpeg" {
		t.Fatalf("got (%q, %q), want (%q, audio/mpeg)", out, mimeType, mp3Path)
	}

	// Unsupported format returns clear error.
	if _, _, err := ConvertAudioFormat(context.Background(), mp3Path, "flac"); err == nil {
		t.Fatalf("expected error for unsupported format flac")
	}
}

func TestFFmpegIntegrationWhenAvailable(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg não instalado neste ambiente; pulando teste de integração")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe não instalado neste ambiente; pulando teste de integração")
	}

	tmp := t.TempDir()
	wavPath := filepath.Join(tmp, "tone.wav")
	genAudio := exec.Command(ffmpegBin, "-y", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-ar", "16000", "-ac", "1", wavPath)
	if out, err := genAudio.CombinedOutput(); err != nil {
		t.Fatalf("gerar wav sintético: %v (%s)", err, string(out))
	}

	// Test ConvertToPTT
	oggBytes, durSec, wf, err := ConvertToPTT(context.Background(), wavPath)
	if err != nil {
		t.Fatalf("ConvertToPTT: %v", err)
	}
	if len(oggBytes) < 100 || !bytes.HasPrefix(oggBytes, []byte("OggS")) {
		t.Fatalf("OGG inválido (len=%d)", len(oggBytes))
	}
	if durSec < 1 || durSec > 3 {
		t.Fatalf("duração inesperada: %d", durSec)
	}
	if len(wf) != WaveformBars {
		t.Fatalf("waveform len = %d, want %d", len(wf), WaveformBars)
	}
	hasSignal := false
	for _, b := range wf {
		if b > 100 {
			t.Fatalf("waveform bar > 100: %d", b)
		}
		if b > 0 {
			hasSignal = true
		}
	}
	if !hasSignal {
		t.Fatalf("expected non-zero waveform signal for 440Hz sine")
	}

	// Test ConvertAudioFormat (ogg -> mp3 and ogg -> wav)
	oggPath := filepath.Join(tmp, "voice.ogg")
	if err := os.WriteFile(oggPath, oggBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mp3Out, mp3Mime, err := ConvertAudioFormat(context.Background(), oggPath, "mp3")
	if err != nil {
		t.Fatalf("ConvertAudioFormat mp3: %v", err)
	}
	if mp3Mime != "audio/mpeg" || !strings.HasSuffix(mp3Out, ".mp3") {
		t.Fatalf("unexpected mp3 result: %q %q", mp3Out, mp3Mime)
	}
	wavOut, wavMime, err := ConvertAudioFormat(context.Background(), oggPath, "wav")
	if err != nil {
		t.Fatalf("ConvertAudioFormat wav: %v", err)
	}
	if wavMime != "audio/wav" || !strings.HasSuffix(wavOut, ".wav") {
		t.Fatalf("unexpected wav result: %q %q", wavOut, wavMime)
	}

	// Test ProbeVideo on synthetic 2s MP4
	mp4Path := filepath.Join(tmp, "clip.mp4")
	genVideo := exec.Command(ffmpegBin, "-y", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=640x360:d=2", "-pix_fmt", "yuv420p", mp4Path)
	if out, err := genVideo.CombinedOutput(); err != nil {
		t.Fatalf("gerar mp4 sintético: %v (%s)", err, string(out))
	}
	vw, vh, vdur, vthumb, err := ProbeVideo(context.Background(), mp4Path)
	if err != nil {
		t.Fatalf("ProbeVideo: %v", err)
	}
	if vw != 640 || vh != 360 || vdur < 1 || vdur > 3 {
		t.Fatalf("ProbeVideo = %dx%d %ds, want 640x360 ~2s", vw, vh, vdur)
	}
	if len(vthumb) < 100 || vthumb[0] != 0xFF || vthumb[1] != 0xD8 {
		t.Fatalf("ProbeVideo JPEG thumb inválida (len=%d)", len(vthumb))
	}
	vtImg, err := jpeg.Decode(bytes.NewReader(vthumb))
	if err != nil {
		t.Fatalf("decode video thumb: %v", err)
	}
	if vtImg.Bounds().Dx() != 320 || vtImg.Bounds().Dy() != 180 {
		t.Fatalf("video thumb = %dx%d, want 320x180", vtImg.Bounds().Dx(), vtImg.Bounds().Dy())
	}
}

func makeSyntheticPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			alpha := uint8(255)
			if x < w/4 && y < h/4 {
				alpha = 0 // exercise alpha flattening onto white
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8((x * 255) / max(1, w)),
				G: uint8((y * 255) / max(1, h)),
				B: 180,
				A: alpha,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}
