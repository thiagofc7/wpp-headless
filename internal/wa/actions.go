package wa

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	localmedia "github.com/thiagofc7/wpp-headless/internal/media"
	localstore "github.com/thiagofc7/wpp-headless/internal/store"
)

type ActionResult struct {
	OK        bool   `json:"ok"`
	Action    string `json:"action,omitempty"`
	ChatJID   string `json:"chat_jid,omitempty"`
	ChatName  string `json:"chat_name,omitempty"`
	MessageID string `json:"message_id,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

type HistoryRequestResult struct {
	OK              bool   `json:"ok"`
	RequestID       string `json:"request_id"`
	ChatJID         string `json:"chat_jid"`
	ChatName        string `json:"chat_name,omitempty"`
	AnchorMessageID string `json:"anchor_message_id"`
	AnchorTimestamp int64  `json:"anchor_ts"`
	RequestedCount  int    `json:"requested_count"`
	Note            string `json:"note"`
}

func (d *Daemon) EditMessage(ctx context.Context, contactQuery, msgID, newText string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	msgID = strings.TrimSpace(msgID)
	newText = strings.TrimSpace(newText)
	if msgID == "" {
		return SendResult{}, errors.New("id da mensagem é obrigatório")
	}
	if newText == "" {
		return SendResult{}, errors.New("novo texto da mensagem está vazio")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	if stored, gerr := d.db.GetMessageByID(target.JID, msgID); gerr == nil && stored != nil && !stored.FromMe {
		return SendResult{}, errors.New("só é possível editar mensagens enviadas por você")
	}

	editMsg := d.cli.BuildEdit(targetJID, types.MessageID(msgID), &waE2E.Message{
		Conversation: proto.String(newText),
	})
	resp, err := d.cli.SendMessage(ctx, targetJID, editMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("editar mensagem: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	_ = d.db.MarkMessageEdited(targetJID.ToNonAD().String(), msgID, newText)

	return SendResult{
		MessageID: msgID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) DeleteMessage(ctx context.Context, contactQuery, msgID string, forEveryone bool) (ActionResult, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return ActionResult{}, errors.New("id da mensagem é obrigatório")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ActionResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	if !forEveryone {
		_ = d.db.MarkMessageRevoked(targetJID.ToNonAD().String(), msgID)
		return ActionResult{
			OK:        true,
			Action:    "delete_local",
			ChatJID:   targetJID.ToNonAD().String(),
			ChatName:  target.Name,
			MessageID: msgID,
			Detail:    "mensagem marcada como apagada no cache local (WhatsApp multi-device não expõe exclusão 'apagar para mim' via appstate)",
		}, nil
	}

	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}

	senderJID := types.EmptyJID
	if stored, gerr := d.db.GetMessageByID(target.JID, msgID); gerr == nil && stored != nil && !stored.FromMe {
		raw := stored.RawSenderJID
		if raw == "" {
			raw = stored.SenderJID
		}
		if raw != "" {
			if parsed, perr := types.ParseJID(raw); perr == nil {
				senderJID = parsed
			}
		}
	}

	revokeMsg := d.cli.BuildRevoke(targetJID, senderJID, types.MessageID(msgID))
	if _, err := d.cli.SendMessage(ctx, targetJID, revokeMsg); err != nil {
		return ActionResult{}, fmt.Errorf("apagar mensagem para todos: %w", err)
	}
	_ = d.db.MarkMessageRevoked(targetJID.ToNonAD().String(), msgID)

	return ActionResult{
		OK:        true,
		Action:    "delete_for_everyone",
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		MessageID: msgID,
	}, nil
}

func (d *Daemon) ReactMessage(ctx context.Context, contactQuery, msgID, emoji string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return ActionResult{}, errors.New("id da mensagem é obrigatório")
	}
	emoji = strings.TrimSpace(emoji)

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ActionResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	var senderJID types.JID
	stored, gerr := d.db.GetMessageByID(target.JID, msgID)
	if gerr == nil && stored != nil {
		if stored.FromMe {
			senderJID = types.EmptyJID
		} else {
			raw := stored.RawSenderJID
			if raw == "" {
				raw = stored.SenderJID
			}
			if parsed, perr := types.ParseJID(raw); perr == nil {
				senderJID = parsed
			} else if targetJID.Server != types.GroupServer {
				senderJID = targetJID
			}
		}
	} else if targetJID.Server != types.GroupServer {
		senderJID = targetJID
	}

	reactMsg := d.cli.BuildReaction(targetJID, senderJID, types.MessageID(msgID), emoji)
	if _, err := d.cli.SendMessage(ctx, targetJID, reactMsg); err != nil {
		return ActionResult{}, fmt.Errorf("reagir à mensagem: %w", err)
	}

	_ = d.db.UpsertReaction(targetJID.ToNonAD().String(), msgID, d.myJIDString(), "Você", emoji, time.Now().Unix())

	action := "react"
	if emoji == "" {
		action = "remove_reaction"
	}
	return ActionResult{
		OK:        true,
		Action:    action,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		MessageID: msgID,
		Detail:    emoji,
	}, nil
}

func (d *Daemon) ForwardMessage(ctx context.Context, fromContact, msgID, toContact string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return SendResult{}, errors.New("id da mensagem é obrigatório")
	}

	var srcMsg *localstore.Message
	var err error
	if from := strings.TrimSpace(fromContact); from != "" {
		srcTarget, serr := d.ResolveTarget(ctx, from, true)
		if serr != nil {
			return SendResult{}, serr
		}
		srcMsg, err = d.db.GetMessageByID(srcTarget.JID, msgID)
	} else {
		srcMsg, err = d.db.GetMessageByIDGlobal(msgID)
	}
	if err != nil {
		return SendResult{}, err
	}
	if srcMsg.Revoked {
		return SendResult{}, errors.New("não é possível encaminhar uma mensagem apagada")
	}

	dstTarget, err := d.ResolveTarget(ctx, toContact, true)
	if err != nil {
		return SendResult{}, err
	}
	dstJID, err := types.ParseJID(dstTarget.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID de destino inválido %q: %w", dstTarget.JID, err)
	}

	fwdCtx := &waE2E.ContextInfo{
		IsForwarded:     proto.Bool(true),
		ForwardingScore: proto.Uint32(1),
	}

	var waMsg *waE2E.Message
	var outMsgType = srcMsg.MsgType
	var outBody = srcMsg.Body
	var outMime = srcMsg.MediaMime
	var outFilename = srcMsg.MediaFilename
	var outMediaMeta *localstore.MediaMeta
	var outSeconds uint32
	var outPTT bool

	hasMediaSource := (srcMsg.MediaMeta != nil && srcMsg.MediaMeta.IsDownloadable()) ||
		(srcMsg.MediaPath != "" && fileExistsNonEmpty(srcMsg.MediaPath))

	if hasMediaSource {
		var data []byte
		if srcMsg.MediaPath != "" && fileExistsNonEmpty(srcMsg.MediaPath) {
			data, err = os.ReadFile(srcMsg.MediaPath)
		} else {
			downloadable, derr := reconstructDownloadable(srcMsg.MediaMeta, srcMsg.MsgType)
			if derr != nil {
				return SendResult{}, derr
			}
			data, err = d.cli.Download(ctx, downloadable)
		}
		if err != nil {
			return SendResult{}, fmt.Errorf("obter mídia para encaminhar: %w", err)
		}

		caption := ""
		var width, height uint32
		if srcMsg.MediaMeta != nil {
			caption = srcMsg.MediaMeta.Caption
			width = srcMsg.MediaMeta.Width
			height = srcMsg.MediaMeta.Height
			outSeconds = srcMsg.MediaMeta.Seconds
			outPTT = srcMsg.MediaMeta.PTT
			if outMime == "" {
				outMime = srcMsg.MediaMeta.MimeType
			}
			if outFilename == "" {
				outFilename = srcMsg.MediaMeta.Filename
			}
		}

		switch srcMsg.MsgType {
		case "image":
			pw, ph, thumb, _ := localmedia.ProbeImage(data)
			if pw > 0 {
				width = pw
			}
			if ph > 0 {
				height = ph
			}
			up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaImage)
			if uerr != nil {
				return SendResult{}, fmt.Errorf("re-upload imagem encaminhada: %w", uerr)
			}
			im := &waE2E.ImageMessage{
				Caption:       optString(caption),
				Mimetype:      optString(outMime),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				JPEGThumbnail: thumb,
				ContextInfo:   fwdCtx,
			}
			if width > 0 {
				im.Width = proto.Uint32(width)
			}
			if height > 0 {
				im.Height = proto.Uint32(height)
			}
			waMsg = &waE2E.Message{ImageMessage: im}
			outMediaMeta = buildUploadedMediaMeta("image", up, outMime, outFilename, caption, 0, false, width, height)

		case "video":
			up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaVideo)
			if uerr != nil {
				return SendResult{}, fmt.Errorf("re-upload vídeo encaminhado: %w", uerr)
			}
			vm := &waE2E.VideoMessage{
				Caption:       optString(caption),
				Mimetype:      optString(outMime),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				ContextInfo:   fwdCtx,
			}
			if width > 0 {
				vm.Width = proto.Uint32(width)
			}
			if height > 0 {
				vm.Height = proto.Uint32(height)
			}
			if outSeconds > 0 {
				vm.Seconds = proto.Uint32(outSeconds)
			}
			waMsg = &waE2E.Message{VideoMessage: vm}
			outMediaMeta = buildUploadedMediaMeta("video", up, outMime, outFilename, caption, outSeconds, false, width, height)

		case "audio":
			up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaAudio)
			if uerr != nil {
				return SendResult{}, fmt.Errorf("re-upload áudio encaminhado: %w", uerr)
			}
			am := &waE2E.AudioMessage{
				Mimetype:      optString(outMime),
				PTT:           proto.Bool(outPTT),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				ContextInfo:   fwdCtx,
			}
			if outSeconds > 0 {
				am.Seconds = proto.Uint32(outSeconds)
			}
			waMsg = &waE2E.Message{AudioMessage: am}
			outMediaMeta = buildUploadedMediaMeta("audio", up, outMime, outFilename, "", outSeconds, outPTT, 0, 0)

		case "sticker":
			up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaImage)
			if uerr != nil {
				return SendResult{}, fmt.Errorf("re-upload figurinha encaminhada: %w", uerr)
			}
			sm := &waE2E.StickerMessage{
				Mimetype:      optString(outMime),
				URL:           proto.String(up.URL),
				DirectPath:    proto.String(up.DirectPath),
				MediaKey:      up.MediaKey,
				FileEncSHA256: up.FileEncSHA256,
				FileSHA256:    up.FileSHA256,
				FileLength:    proto.Uint64(up.FileLength),
				ContextInfo:   fwdCtx,
			}
			if width > 0 {
				sm.Width = proto.Uint32(width)
			}
			if height > 0 {
				sm.Height = proto.Uint32(height)
			}
			waMsg = &waE2E.Message{StickerMessage: sm}
			outMediaMeta = buildUploadedMediaMeta("sticker", up, outMime, "", "", 0, false, width, height)

		default:
			up, uerr := d.cli.Upload(ctx, data, whatsmeow.MediaDocument)
			if uerr != nil {
				return SendResult{}, fmt.Errorf("re-upload documento encaminhado: %w", uerr)
			}
			waMsg = &waE2E.Message{
				DocumentMessage: &waE2E.DocumentMessage{
					Title:         optString(outFilename),
					FileName:      optString(outFilename),
					Caption:       optString(caption),
					Mimetype:      optString(outMime),
					URL:           proto.String(up.URL),
					DirectPath:    proto.String(up.DirectPath),
					MediaKey:      up.MediaKey,
					FileEncSHA256: up.FileEncSHA256,
					FileSHA256:    up.FileSHA256,
					FileLength:    proto.Uint64(up.FileLength),
					ContextInfo:   fwdCtx,
				},
			}
			outMsgType = "document"
			outMediaMeta = buildUploadedMediaMeta("document", up, outMime, outFilename, caption, 0, false, 0, 0)
		}
	} else {
		text := strings.TrimSpace(srcMsg.Body)
		if text == "" {
			return SendResult{}, errors.New("mensagem original não possui conteúdo encaminhável")
		}
		outMsgType = "text"
		outBody = text
		waMsg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(text),
				ContextInfo: fwdCtx,
			},
		}
	}

	resp, err := d.cli.SendMessage(ctx, dstJID, waMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("encaminhar mensagem: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	myJID := d.myJIDString()
	_ = d.db.SaveMessage(localstore.Message{
		ID:            resp.ID,
		ChatJID:       dstJID.ToNonAD().String(),
		SenderJID:     myJID,
		RawSenderJID:  myJID,
		SenderName:    "Você",
		FromMe:        true,
		Timestamp:     ts,
		MsgType:       outMsgType,
		Body:          outBody,
		MediaMime:     outMime,
		MediaFilename: outFilename,
		MediaMeta:     outMediaMeta,
		MediaSeconds:  outSeconds,
		IsPTT:         outPTT,
	}, "", dstJID.Server == types.GroupServer, dstTarget.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   dstJID.ToNonAD().String(),
		ChatName:  dstTarget.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) MarkRead(ctx context.Context, contactQuery string, msgIDs []string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ActionResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	type senderBatch struct {
		sender types.JID
		ids    []types.MessageID
	}
	bySender := map[string]*senderBatch{}
	var senderOrder []string

	addToBatch := func(sender types.JID, id string) {
		key := sender.String()
		b, ok := bySender[key]
		if !ok {
			b = &senderBatch{sender: sender}
			bySender[key] = b
			senderOrder = append(senderOrder, key)
		}
		b.ids = append(b.ids, types.MessageID(id))
	}

	var cleanIDs []string
	for _, id := range msgIDs {
		if id = strings.TrimSpace(id); id != "" {
			cleanIDs = append(cleanIDs, id)
		}
	}

	isGroup := targetJID.Server == types.GroupServer
	if len(cleanIDs) == 0 {
		recent, rerr := d.db.GetMessages(target.JID, 30, 0)
		if rerr == nil {
			for i := len(recent) - 1; i >= 0; i-- {
				m := recent[i]
				if m.FromMe || m.Revoked || m.ID == "" {
					continue
				}
				sender := types.EmptyJID
				if isGroup {
					raw := m.RawSenderJID
					if raw == "" {
						raw = m.SenderJID
					}
					if parsed, perr := types.ParseJID(raw); perr == nil {
						sender = parsed
					}
				}
				addToBatch(sender, m.ID)
			}
		}
	} else {
		for _, id := range cleanIDs {
			sender := types.EmptyJID
			if isGroup {
				if stored, gerr := d.db.GetMessageByID(target.JID, id); gerr == nil && stored != nil {
					raw := stored.RawSenderJID
					if raw == "" {
						raw = stored.SenderJID
					}
					if parsed, perr := types.ParseJID(raw); perr == nil {
						sender = parsed
					}
				}
			}
			addToBatch(sender, id)
		}
	}

	now := time.Now()
	totalMarked := 0
	for _, key := range senderOrder {
		b := bySender[key]
		if len(b.ids) == 0 {
			continue
		}
		if err := d.cli.MarkRead(ctx, b.ids, now, targetJID, b.sender); err != nil {
			return ActionResult{}, fmt.Errorf("marcar como lida: %w", err)
		}
		totalMarked += len(b.ids)
	}

	_ = d.db.ClearChatUnread(targetJID.ToNonAD().String())

	return ActionResult{
		OK:       true,
		Action:   "mark_read",
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   fmt.Sprintf("%d mensagem(ns) marcada(s) como lida(s)", totalMarked),
	}, nil
}

func (d *Daemon) SendPoll(ctx context.Context, contactQuery, question string, options []string, multiSelect bool, replyToID string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return SendResult{}, errors.New("pergunta da enquete é obrigatória")
	}

	var cleanOpts []string
	seen := map[string]bool{}
	for _, o := range options {
		o = strings.TrimSpace(o)
		if o != "" && !seen[o] {
			seen[o] = true
			cleanOpts = append(cleanOpts, o)
		}
	}
	if len(cleanOpts) < 2 {
		return SendResult{}, errors.New("enquete precisa de pelo menos 2 opções distintas")
	}
	if len(cleanOpts) > 12 {
		return SendResult{}, errors.New("WhatsApp permite no máximo 12 opções por enquete")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	selectableCount := 1
	if multiSelect {
		selectableCount = 0
	}
	pollMsg := d.cli.BuildPollCreation(question, cleanOpts, selectableCount)

	var quotedBody string
	if strings.TrimSpace(replyToID) != "" {
		var ctxInfo *waE2E.ContextInfo
		ctxInfo, quotedBody = d.buildReplyContextInfo(target.JID, replyToID)
		switch {
		case pollMsg.PollCreationMessage != nil:
			pollMsg.PollCreationMessage.ContextInfo = ctxInfo
		case pollMsg.PollCreationMessageV2 != nil:
			pollMsg.PollCreationMessageV2.ContextInfo = ctxInfo
		case pollMsg.PollCreationMessageV3 != nil:
			pollMsg.PollCreationMessageV3.ContextInfo = ctxInfo
		}
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, pollMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar enquete: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	myJID := d.myJIDString()
	body := fmt.Sprintf("[enquete: %s] (%s)", question, strings.Join(cleanOpts, " | "))
	_ = d.db.SaveMessage(localstore.Message{
		ID:           resp.ID,
		ChatJID:      targetJID.ToNonAD().String(),
		SenderJID:    myJID,
		RawSenderJID: myJID,
		SenderName:   "Você",
		FromMe:       true,
		Timestamp:    ts,
		MsgType:      "poll",
		Body:         body,
		QuotedID:     strings.TrimSpace(replyToID),
		QuotedBody:   quotedBody,
	}, "", targetJID.Server == types.GroupServer, target.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) VotePoll(ctx context.Context, contactQuery, pollMsgID string, selectedOptions []string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	pollMsgID = strings.TrimSpace(pollMsgID)
	if pollMsgID == "" {
		return SendResult{}, errors.New("id da enquete é obrigatório")
	}
	var cleanOpts []string
	for _, o := range selectedOptions {
		if o = strings.TrimSpace(o); o != "" {
			cleanOpts = append(cleanOpts, o)
		}
	}
	if len(cleanOpts) == 0 {
		return SendResult{}, errors.New("informe ao menos uma opção para votar")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	stored, err := d.db.GetMessageByID(target.JID, pollMsgID)
	if err != nil {
		return SendResult{}, fmt.Errorf("enquete %s não encontrada no histórico local: %w", pollMsgID, err)
	}

	var pollSender types.JID
	if stored.FromMe {
		pollSender = d.myJID()
	} else {
		raw := stored.RawSenderJID
		if raw == "" {
			raw = stored.SenderJID
		}
		if parsed, perr := types.ParseJID(raw); perr == nil {
			pollSender = parsed
		} else if targetJID.Server != types.GroupServer {
			pollSender = targetJID
		}
	}

	pollInfo := &types.MessageInfo{
		MessageSource: types.MessageSource{
			Chat:     targetJID,
			Sender:   pollSender,
			IsFromMe: stored.FromMe,
			IsGroup:  targetJID.Server == types.GroupServer,
		},
		ID:        types.MessageID(pollMsgID),
		Timestamp: time.Unix(stored.Timestamp, 0),
	}

	voteMsg, err := d.cli.BuildPollVote(ctx, pollInfo, cleanOpts)
	if err != nil {
		return SendResult{}, fmt.Errorf("montar voto da enquete: %w", err)
	}
	resp, err := d.cli.SendMessage(ctx, targetJID, voteMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar voto da enquete: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) SendLocation(ctx context.Context, contactQuery string, lat, lon float64, name, address, replyToID string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return SendResult{}, fmt.Errorf("coordenadas inválidas (lat=%.6f, lon=%.6f)", lat, lon)
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	name = strings.TrimSpace(name)
	address = strings.TrimSpace(address)
	ctxInfo, quotedBody := d.buildReplyContextInfo(target.JID, replyToID)

	waMsg := &waE2E.Message{
		LocationMessage: &waE2E.LocationMessage{
			DegreesLatitude:  proto.Float64(lat),
			DegreesLongitude: proto.Float64(lon),
			Name:             optString(name),
			Address:          optString(address),
			ContextInfo:      ctxInfo,
		},
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, waMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar localização: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	body := fmt.Sprintf("[localização: %.5f, %.5f]", lat, lon)
	if name != "" {
		body = fmt.Sprintf("[localização: %s (%.5f, %.5f)]", name, lat, lon)
	}
	myJID := d.myJIDString()
	_ = d.db.SaveMessage(localstore.Message{
		ID:           resp.ID,
		ChatJID:      targetJID.ToNonAD().String(),
		SenderJID:    myJID,
		RawSenderJID: myJID,
		SenderName:   "Você",
		FromMe:       true,
		Timestamp:    ts,
		MsgType:      "location",
		Body:         body,
		QuotedID:     strings.TrimSpace(replyToID),
		QuotedBody:   quotedBody,
	}, "", targetJID.Server == types.GroupServer, target.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) SendContactCard(ctx context.Context, contactQuery, fullName, phone, replyToID string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	fullName = strings.TrimSpace(fullName)
	if fullName == "" {
		return SendResult{}, errors.New("nome do contato é obrigatório")
	}
	digits := localstore.DigitsOnly(phone)
	if len(digits) < 8 {
		return SendResult{}, errors.New("telefone inválido para cartão de contato")
	}
	if len(digits) == 10 || len(digits) == 11 {
		digits = "55" + digits
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	safeName := escapeVCardValue(fullName)
	vcard := fmt.Sprintf(
		"BEGIN:VCARD\nVERSION:3.0\nN:;%s;;;\nFN:%s\nTEL;type=CELL;type=VOICE;waid=%s:+%s\nEND:VCARD",
		safeName, safeName, digits, digits,
	)

	ctxInfo, quotedBody := d.buildReplyContextInfo(target.JID, replyToID)
	waMsg := &waE2E.Message{
		ContactMessage: &waE2E.ContactMessage{
			DisplayName: proto.String(fullName),
			Vcard:       proto.String(vcard),
			ContextInfo: ctxInfo,
		},
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, waMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar cartão de contato: %w", err)
	}

	ts := resp.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}
	myJID := d.myJIDString()
	_ = d.db.SaveMessage(localstore.Message{
		ID:           resp.ID,
		ChatJID:      targetJID.ToNonAD().String(),
		SenderJID:    myJID,
		RawSenderJID: myJID,
		SenderName:   "Você",
		FromMe:       true,
		Timestamp:    ts,
		MsgType:      "contact",
		Body:         fmt.Sprintf("[contato: %s]", fullName),
		QuotedID:     strings.TrimSpace(replyToID),
		QuotedBody:   quotedBody,
	}, "", targetJID.Server == types.GroupServer, target.Name, "")

	return SendResult{
		MessageID: resp.ID,
		ChatJID:   targetJID.ToNonAD().String(),
		ChatName:  target.Name,
		Timestamp: ts,
	}, nil
}

func (d *Daemon) SendChatPresence(ctx context.Context, contactQuery, state, mediaType string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ActionResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	var cpState types.ChatPresence
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "", "composing", "typing", "digitando":
		cpState = types.ChatPresenceComposing
	case "paused", "stop", "parar":
		cpState = types.ChatPresencePaused
	default:
		return ActionResult{}, fmt.Errorf("estado de digitação inválido %q (use 'composing' ou 'paused')", state)
	}

	var cpMedia types.ChatPresenceMedia
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "", "text", "texto":
		cpMedia = types.ChatPresenceMediaText
	case "audio", "áudio", "voice", "voz":
		cpMedia = types.ChatPresenceMediaAudio
	default:
		return ActionResult{}, fmt.Errorf("tipo de mídia de presença inválido %q (use 'text' ou 'audio')", mediaType)
	}

	if err := d.cli.SendChatPresence(ctx, targetJID, cpState, cpMedia); err != nil {
		return ActionResult{}, fmt.Errorf("enviar estado de digitação: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "chat_presence",
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   fmt.Sprintf("%s (%s)", string(cpState), mediaTypeLabel(cpMedia)),
	}, nil
}

func (d *Daemon) SendPresence(ctx context.Context, state string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	var pState types.Presence
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "available", "online":
		pState = types.PresenceAvailable
	case "unavailable", "offline":
		pState = types.PresenceUnavailable
	default:
		return ActionResult{}, fmt.Errorf("estado de presença inválido %q (use 'available'/'online' ou 'unavailable'/'offline')", state)
	}

	if err := d.cli.SendPresence(ctx, pState); err != nil {
		return ActionResult{}, fmt.Errorf("atualizar presença: %w", err)
	}
	return ActionResult{
		OK:     true,
		Action: "presence",
		Detail: string(pState),
	}, nil
}

func (d *Daemon) RequestOlderHistory(ctx context.Context, contactQuery string, count int) (HistoryRequestResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return HistoryRequestResult{}, err
	}
	if count <= 0 {
		count = 50
	}
	if count > 500 {
		count = 500
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return HistoryRequestResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return HistoryRequestResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	oldest, err := d.db.GetOldestMessage(target.JID)
	if err != nil {
		return HistoryRequestResult{}, fmt.Errorf("nenhuma mensagem local encontrada nessa conversa para ancorar o histórico: %w", err)
	}

	var anchorSender types.JID
	if oldest.FromMe {
		anchorSender = d.myJID()
	} else {
		raw := oldest.RawSenderJID
		if raw == "" {
			raw = oldest.SenderJID
		}
		if parsed, perr := types.ParseJID(raw); perr == nil {
			anchorSender = parsed
		} else if targetJID.Server != types.GroupServer {
			anchorSender = targetJID
		}
	}

	lastKnown := &types.MessageInfo{
		MessageSource: types.MessageSource{
			Chat:     targetJID,
			Sender:   anchorSender,
			IsFromMe: oldest.FromMe,
			IsGroup:  targetJID.Server == types.GroupServer,
		},
		ID:        types.MessageID(oldest.ID),
		Timestamp: time.Unix(oldest.Timestamp, 0),
	}

	reqMsg := d.cli.BuildHistorySyncRequest(lastKnown, count)
	resp, err := d.cli.SendPeerMessage(ctx, reqMsg)
	if err != nil {
		return HistoryRequestResult{}, fmt.Errorf("solicitar histórico antigo ao celular: %w", err)
	}

	return HistoryRequestResult{
		OK:              true,
		RequestID:       resp.ID,
		ChatJID:         targetJID.ToNonAD().String(),
		ChatName:        target.Name,
		AnchorMessageID: oldest.ID,
		AnchorTimestamp: oldest.Timestamp,
		RequestedCount:  count,
		Note:            "solicitação enviada ao celular; as mensagens antigas chegarão de forma assíncrona em alguns segundos via HistorySync",
	}, nil
}

func buildUploadedMediaMeta(mediaType string, up whatsmeow.UploadResponse, mimeType, filename, caption string, seconds uint32, ptt bool, width, height uint32) *localstore.MediaMeta {
	return &localstore.MediaMeta{
		MediaType:     mediaType,
		URL:           up.URL,
		DirectPath:    up.DirectPath,
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    up.FileLength,
		MimeType:      mimeType,
		Filename:      filename,
		Caption:       caption,
		Seconds:       seconds,
		PTT:           ptt,
		Width:         width,
		Height:        height,
	}
}

func fileExistsNonEmpty(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
}

func escapeVCardValue(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, ";", "\\;")
	s = strings.ReplaceAll(s, ",", "\\,")
	return s
}

func mediaTypeLabel(m types.ChatPresenceMedia) string {
	if m == types.ChatPresenceMediaAudio {
		return "audio"
	}
	return "text"
}
