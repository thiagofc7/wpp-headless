package wa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	localmedia "github.com/thiagofc7/wpp-headless/internal/media"
	localstore "github.com/thiagofc7/wpp-headless/internal/store"
)

type DownloadOptions struct {
	Contact      string `json:"contact,omitempty"`
	MessageID    string `json:"message_id"`
	OutPath      string `json:"out_path,omitempty"`
	TargetFormat string `json:"format,omitempty"` // "", "mp3", "wav" (conversão local de áudio)
	Force        bool   `json:"force,omitempty"`
}

type DownloadResult struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
	ChatName  string `json:"chat_name,omitempty"`
	MsgType   string `json:"msg_type"`
	Path      string `json:"path"`
	MimeType  string `json:"mime_type"`
	Filename  string `json:"filename,omitempty"`
	Size      int64  `json:"size"`
	Cached    bool   `json:"cached"`
	Converted bool   `json:"converted,omitempty"`
}

type SendFileOptions struct {
	Caption    string `json:"caption,omitempty"`
	ReplyToID  string `json:"reply_to,omitempty"`
	AsDocument bool   `json:"as_document,omitempty"`
	ViewOnce   bool   `json:"view_once,omitempty"`
}

func (d *Daemon) DownloadMedia(ctx context.Context, opts DownloadOptions) (DownloadResult, error) {
	msgID := strings.TrimSpace(opts.MessageID)
	if msgID == "" {
		return DownloadResult{}, errors.New("id da mensagem é obrigatório")
	}

	var msg *localstore.Message
	var err error
	if contact := strings.TrimSpace(opts.Contact); contact != "" {
		target, terr := d.ResolveTarget(ctx, contact, true)
		if terr != nil {
			return DownloadResult{}, terr
		}
		msg, err = d.db.GetMessageByID(target.JID, msgID)
	} else {
		msg, err = d.db.GetMessageByIDGlobal(msgID)
	}
	if err != nil {
		return DownloadResult{}, err
	}
	if msg.Revoked {
		return DownloadResult{}, errors.New("mensagem foi apagada e não possui mídia disponível")
	}

	var cachedPath string
	usedCache := false
	if !opts.Force && msg.MediaPath != "" {
		if fi, serr := os.Stat(msg.MediaPath); serr == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			cachedPath = msg.MediaPath
			usedCache = true
		}
	}

	mimeType := msg.MediaMime
	if mimeType == "" && msg.MediaMeta != nil {
		mimeType = msg.MediaMeta.MimeType
	}
	origFilename := msg.MediaFilename
	if origFilename == "" && msg.MediaMeta != nil {
		origFilename = msg.MediaMeta.Filename
	}

	if cachedPath == "" {
		if err := d.requireLoggedIn(); err != nil {
			return DownloadResult{}, err
		}
		if msg.MediaMeta == nil || !msg.MediaMeta.IsDownloadable() {
			switch msg.MsgType {
			case "image", "video", "audio", "document", "sticker":
				return DownloadResult{}, errors.New("mensagem de mídia sem metadados de download no cache (sincronizada antes da atualização; rode 'wpp historico <contato>' ou baixe uma mídia recente)")
			default:
				return DownloadResult{}, fmt.Errorf("mensagem %s (%s) não contém mídia baixável", msg.ID, msg.MsgType)
			}
		}

		downloadable, derr := reconstructDownloadable(msg.MediaMeta, msg.MsgType)
		if derr != nil {
			return DownloadResult{}, derr
		}
		data, derr := d.cli.Download(ctx, downloadable)
		if derr != nil {
			return DownloadResult{}, fmt.Errorf("baixar mídia do WhatsApp: %w", derr)
		}
		if len(data) == 0 {
			return DownloadResult{}, errors.New("mídia baixada está vazia")
		}
		if mimeType == "" {
			mimeType = http.DetectContentType(data)
		}

		cacheDir := localmedia.MediaCacheDir(d.dataDir)
		savedPath, serr := localmedia.SaveBytes(cacheDir, msg.ID, mimeType, origFilename, data)
		if serr != nil {
			return DownloadResult{}, fmt.Errorf("salvar mídia em cache: %w", serr)
		}
		_ = d.db.SetMessageMediaPath(msg.ChatJID, msg.ID, savedPath)
		cachedPath = savedPath
	}

	finalPath := cachedPath
	finalMime := mimeType
	converted := false

	if targetFmt := strings.ToLower(strings.TrimSpace(opts.TargetFormat)); targetFmt != "" {
		convPath, convMime, cerr := localmedia.ConvertAudioFormat(ctx, cachedPath, targetFmt)
		if cerr != nil {
			return DownloadResult{}, fmt.Errorf("converter áudio para %s: %w", targetFmt, cerr)
		}
		finalPath = convPath
		if convMime != "" {
			finalMime = convMime
		}
		converted = filepath.Clean(convPath) != filepath.Clean(cachedPath)
	}

	if outPath := strings.TrimSpace(opts.OutPath); outPath != "" {
		dest := outPath
		if strings.HasSuffix(outPath, string(os.PathSeparator)) {
			dest = filepath.Join(outPath, filepath.Base(finalPath))
		} else if fi, serr := os.Stat(outPath); serr == nil && fi.IsDir() {
			dest = filepath.Join(outPath, filepath.Base(finalPath))
		}
		if filepath.Clean(dest) != filepath.Clean(finalPath) {
			if cerr := copyFileAtomic(finalPath, dest); cerr != nil {
				return DownloadResult{}, fmt.Errorf("copiar mídia para %s: %w", dest, cerr)
			}
		}
		finalPath = dest
	}

	fi, err := os.Stat(finalPath)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("verificar arquivo baixado: %w", err)
	}
	if finalMime == "" {
		finalMime = mime.TypeByExtension(strings.ToLower(filepath.Ext(finalPath)))
	}
	outName := filepath.Base(finalPath)
	if origFilename != "" && !converted && strings.TrimSpace(opts.OutPath) == "" {
		outName = origFilename
	}

	return DownloadResult{
		MessageID: msg.ID,
		ChatJID:   msg.ChatJID,
		ChatName:  msg.ChatName,
		MsgType:   msg.MsgType,
		Path:      finalPath,
		MimeType:  finalMime,
		Filename:  outName,
		Size:      fi.Size(),
		Cached:    usedCache,
		Converted: converted,
	}, nil
}

func (d *Daemon) SendFile(ctx context.Context, contactQuery string, filePath string, caption string) (SendResult, error) {
	return d.SendFileWithOptions(ctx, contactQuery, filePath, SendFileOptions{Caption: caption})
}

func (d *Daemon) SendFileWithOptions(ctx context.Context, contactQuery string, filePath string, opts SendFileOptions) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return SendResult{}, fmt.Errorf("ler arquivo: %w", err)
	}
	if len(data) == 0 {
		return SendResult{}, errors.New("arquivo vazio")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido: %w", err)
	}

	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(filePath)))
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	baseName := filepath.Base(filePath)
	ctxInfo, quotedBody := d.buildReplyContextInfo(target.JID, opts.ReplyToID)

	var waMsg *waE2E.Message
	var msgType, body string
	var mediaMeta *localstore.MediaMeta
	var mediaSeconds uint32

	switch {
	case !opts.AsDocument && strings.HasPrefix(mimeType, "image/"):
		w, h, thumb, _ := localmedia.ProbeImage(data)
		up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaImage)
		if uerr != nil {
			return SendResult{}, fmt.Errorf("upload imagem: %w", uerr)
		}
		imgMsg := &waE2E.ImageMessage{
			Caption:       proto.String(opts.Caption),
			Mimetype:      proto.String(mimeType),
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			JPEGThumbnail: thumb,
			ContextInfo:   ctxInfo,
		}
		if w > 0 {
			imgMsg.Width = proto.Uint32(w)
		}
		if h > 0 {
			imgMsg.Height = proto.Uint32(h)
		}
		if opts.ViewOnce {
			imgMsg.ViewOnce = proto.Bool(true)
		}
		waMsg = &waE2E.Message{ImageMessage: imgMsg}
		msgType = "image"
		body = formatMediaBody("imagem", opts.Caption, baseName)
		mediaMeta = &localstore.MediaMeta{
			MediaType:     "image",
			URL:           up.URL,
			DirectPath:    up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    up.FileLength,
			MimeType:      mimeType,
			Filename:      baseName,
			Caption:       opts.Caption,
			Width:         w,
			Height:        h,
			ViewOnce:      opts.ViewOnce,
		}

	case !opts.AsDocument && strings.HasPrefix(mimeType, "video/"):
		w, h, sec, thumb, _ := localmedia.ProbeVideo(ctx, filePath)
		up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaVideo)
		if uerr != nil {
			return SendResult{}, fmt.Errorf("upload vídeo: %w", uerr)
		}
		vidMsg := &waE2E.VideoMessage{
			Caption:       proto.String(opts.Caption),
			Mimetype:      proto.String(mimeType),
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			JPEGThumbnail: thumb,
			ContextInfo:   ctxInfo,
		}
		if w > 0 {
			vidMsg.Width = proto.Uint32(w)
		}
		if h > 0 {
			vidMsg.Height = proto.Uint32(h)
		}
		if sec > 0 {
			vidMsg.Seconds = proto.Uint32(sec)
			mediaSeconds = sec
		}
		if opts.ViewOnce {
			vidMsg.ViewOnce = proto.Bool(true)
		}
		waMsg = &waE2E.Message{VideoMessage: vidMsg}
		msgType = "video"
		body = formatMediaBody("vídeo", opts.Caption, baseName)
		mediaMeta = &localstore.MediaMeta{
			MediaType:     "video",
			URL:           up.URL,
			DirectPath:    up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    up.FileLength,
			MimeType:      mimeType,
			Filename:      baseName,
			Caption:       opts.Caption,
			Seconds:       sec,
			Width:         w,
			Height:        h,
			ViewOnce:      opts.ViewOnce,
		}

	case !opts.AsDocument && strings.HasPrefix(mimeType, "audio/"):
		up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaAudio)
		if uerr != nil {
			return SendResult{}, fmt.Errorf("upload áudio: %w", uerr)
		}
		audMsg := &waE2E.AudioMessage{
			Mimetype:      proto.String(mimeType),
			URL:           proto.String(up.URL),
			DirectPath:    proto.String(up.DirectPath),
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    proto.Uint64(up.FileLength),
			ContextInfo:   ctxInfo,
		}
		if opts.ViewOnce {
			audMsg.ViewOnce = proto.Bool(true)
		}
		waMsg = &waE2E.Message{AudioMessage: audMsg}
		msgType = "audio"
		body = formatMediaBody("áudio", opts.Caption, baseName)
		mediaMeta = &localstore.MediaMeta{
			MediaType:     "audio",
			URL:           up.URL,
			DirectPath:    up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    up.FileLength,
			MimeType:      mimeType,
			Filename:      baseName,
			ViewOnce:      opts.ViewOnce,
		}

	default:
		up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaDocument)
		if uerr != nil {
			return SendResult{}, fmt.Errorf("upload documento: %w", uerr)
		}
		waMsg = &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				Title:         proto.String(baseName),
				FileName:      proto.String(baseName),
				Caption:       proto.String(opts.Caption),
				Mimetype:      proto.String(mimeType),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				ContextInfo:   ctxInfo,
			},
		}
		msgType = "document"
		body = formatMediaBody("documento", opts.Caption, baseName)
		mediaMeta = &localstore.MediaMeta{
			MediaType:     "document",
			URL:           up.URL,
			DirectPath:    up.DirectPath,
			MediaKey:      up.MediaKey,
			FileEncSHA256: up.FileEncSHA256,
			FileSHA256:    up.FileSHA256,
			FileLength:    up.FileLength,
			MimeType:      mimeType,
			Filename:      baseName,
			Caption:       opts.Caption,
		}
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, waMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar arquivo: %w", err)
	}
	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	myJID := d.myJIDString()
	_ = d.db.SaveMessage(localstore.Message{
		ID:            resp.ID,
		ChatJID:       targetJID.ToNonAD().String(),
		SenderJID:     myJID,
		RawSenderJID:  myJID,
		SenderName:    "Você",
		FromMe:        true,
		Timestamp:     ts,
		MsgType:       msgType,
		Body:          body,
		QuotedID:      strings.TrimSpace(opts.ReplyToID),
		QuotedBody:    quotedBody,
		MediaMime:     mimeType,
		MediaFilename: baseName,
		MediaMeta:     mediaMeta,
		MediaSeconds:  mediaSeconds,
	}, "", targetJID.Server == types.GroupServer, target.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) SendAudio(ctx context.Context, contactQuery string, filePath string, ptt bool, replyToID string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	if _, err := os.Stat(filePath); err != nil {
		return SendResult{}, fmt.Errorf("ler arquivo de áudio: %w", err)
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido: %w", err)
	}

	ctxInfo, quotedBody := d.buildReplyContextInfo(target.JID, replyToID)
	baseName := filepath.Base(filePath)

	var uploadData []byte
	var mimeType string
	var durationSec uint32
	var waveform []byte
	var body string

	if ptt {
		oggBytes, dur, wf, cerr := localmedia.ConvertToPTT(ctx, filePath)
		if cerr != nil {
			return SendResult{}, fmt.Errorf("converter para nota de voz PTT: %w", cerr)
		}
		uploadData = oggBytes
		mimeType = "audio/ogg; codecs=opus"
		durationSec = dur
		waveform = wf
		if durationSec > 0 {
			body = fmt.Sprintf("[nota de voz %ds]", durationSec)
		} else {
			body = "[nota de voz]"
		}
	} else {
		raw, rerr := os.ReadFile(filePath)
		if rerr != nil {
			return SendResult{}, fmt.Errorf("ler áudio: %w", rerr)
		}
		if len(raw) == 0 {
			return SendResult{}, errors.New("arquivo de áudio vazio")
		}
		uploadData = raw
		mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(filePath)))
		if mimeType == "" || !strings.HasPrefix(mimeType, "audio/") {
			detected := http.DetectContentType(raw)
			if strings.HasPrefix(detected, "audio/") {
				mimeType = detected
			} else {
				mimeType = "audio/mpeg"
			}
		}
		body = formatMediaBody("áudio", "", baseName)
	}

	up, err := d.cli.Upload(ctx, uploadData, whatsmeow.MediaAudio)
	if err != nil {
		return SendResult{}, fmt.Errorf("upload áudio: %w", err)
	}

	audMsg := &waE2E.AudioMessage{
		Mimetype:      proto.String(mimeType),
		PTT:           proto.Bool(ptt),
		URL:           proto.String(up.URL),
		DirectPath:    proto.String(up.DirectPath),
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    proto.Uint64(up.FileLength),
		ContextInfo:   ctxInfo,
	}
	if durationSec > 0 {
		audMsg.Seconds = proto.Uint32(durationSec)
	}
	if len(waveform) > 0 {
		audMsg.Waveform = waveform
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, &waE2E.Message{AudioMessage: audMsg})
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar áudio: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	myJID := d.myJIDString()
	mediaMeta := &localstore.MediaMeta{
		MediaType:     "audio",
		URL:           up.URL,
		DirectPath:    up.DirectPath,
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    up.FileLength,
		MimeType:      mimeType,
		Filename:      baseName,
		Seconds:       durationSec,
		PTT:           ptt,
	}

	_ = d.db.SaveMessage(localstore.Message{
		ID:            resp.ID,
		ChatJID:       targetJID.ToNonAD().String(),
		SenderJID:     myJID,
		RawSenderJID:  myJID,
		SenderName:    "Você",
		FromMe:        true,
		Timestamp:     ts,
		MsgType:       "audio",
		Body:          body,
		QuotedID:      strings.TrimSpace(replyToID),
		QuotedBody:    quotedBody,
		MediaMime:     mimeType,
		MediaFilename: baseName,
		MediaMeta:     mediaMeta,
		MediaSeconds:  durationSec,
		IsPTT:         ptt,
	}, "", targetJID.Server == types.GroupServer, target.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func reconstructDownloadable(mm *localstore.MediaMeta, fallbackType string) (whatsmeow.DownloadableMessage, error) {
	if mm == nil || !mm.IsDownloadable() {
		return nil, errors.New("metadados de mídia ausentes ou incompletos")
	}
	kind := mm.MediaType
	if kind == "" {
		kind = fallbackType
	}
	switch kind {
	case "image":
		return &waE2E.ImageMessage{
			URL:           optString(mm.URL),
			DirectPath:    optString(mm.DirectPath),
			MediaKey:      mm.MediaKey,
			FileEncSHA256: mm.FileEncSHA256,
			FileSHA256:    mm.FileSHA256,
			FileLength:    proto.Uint64(mm.FileLength),
			Mimetype:      optString(mm.MimeType),
		}, nil
	case "video":
		return &waE2E.VideoMessage{
			URL:           optString(mm.URL),
			DirectPath:    optString(mm.DirectPath),
			MediaKey:      mm.MediaKey,
			FileEncSHA256: mm.FileEncSHA256,
			FileSHA256:    mm.FileSHA256,
			FileLength:    proto.Uint64(mm.FileLength),
			Mimetype:      optString(mm.MimeType),
		}, nil
	case "audio":
		return &waE2E.AudioMessage{
			URL:           optString(mm.URL),
			DirectPath:    optString(mm.DirectPath),
			MediaKey:      mm.MediaKey,
			FileEncSHA256: mm.FileEncSHA256,
			FileSHA256:    mm.FileSHA256,
			FileLength:    proto.Uint64(mm.FileLength),
			Mimetype:      optString(mm.MimeType),
		}, nil
	case "document":
		return &waE2E.DocumentMessage{
			URL:           optString(mm.URL),
			DirectPath:    optString(mm.DirectPath),
			MediaKey:      mm.MediaKey,
			FileEncSHA256: mm.FileEncSHA256,
			FileSHA256:    mm.FileSHA256,
			FileLength:    proto.Uint64(mm.FileLength),
			Mimetype:      optString(mm.MimeType),
			FileName:      optString(mm.Filename),
		}, nil
	case "sticker":
		return &waE2E.StickerMessage{
			URL:           optString(mm.URL),
			DirectPath:    optString(mm.DirectPath),
			MediaKey:      mm.MediaKey,
			FileEncSHA256: mm.FileEncSHA256,
			FileSHA256:    mm.FileSHA256,
			FileLength:    proto.Uint64(mm.FileLength),
			Mimetype:      optString(mm.MimeType),
		}, nil
	default:
		return nil, fmt.Errorf("tipo de mídia não suportado para download: %q", kind)
	}
}

func copyFileAtomic(srcPath, dstPath string) error {
	parent := filepath.Dir(dstPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(parent, ".wpp-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
