package wa

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	localstore "github.com/thiagofc7/wpp-headless/internal/store"
)

func TestExtractMessageContentMediaMeta(t *testing.T) {
	mediaKey := []byte{1, 2, 3, 4}
	encHash := []byte{5, 6, 7, 8}
	shaHash := []byte{9, 10, 11, 12}

	t.Run("view-once image", func(t *testing.T) {
		raw := &waE2E.Message{
			ViewOnceMessageV2: &waE2E.FutureProofMessage{
				Message: &waE2E.Message{
					ImageMessage: &waE2E.ImageMessage{
						URL:           proto.String("https://mmg.whatsapp.net/img"),
						DirectPath:    proto.String("/v/t62.7118-24/img"),
						MediaKey:      mediaKey,
						FileEncSHA256: encHash,
						FileSHA256:    shaHash,
						FileLength:    proto.Uint64(1234),
						Mimetype:      proto.String("image/jpeg"),
						Caption:       proto.String("foto secreta"),
						Width:         proto.Uint32(800),
						Height:        proto.Uint32(600),
					},
				},
			},
		}
		unwrapped, isVO := unwrapMessageWithFlags(raw)
		if !isVO {
			t.Fatalf("expected viewOnce=true")
		}
		ext := extractMessageContent(unwrapped, isVO)
		if ext.msgType != "image" || ext.mediaMeta == nil {
			t.Fatalf("unexpected extracted image: %+v", ext)
		}
		if !ext.mediaMeta.ViewOnce || !ext.mediaMeta.IsDownloadable() || ext.mediaMeta.Width != 800 || ext.mediaMeta.Height != 600 {
			t.Fatalf("unexpected MediaMeta: %+v", ext.mediaMeta)
		}
		dl, err := reconstructDownloadable(ext.mediaMeta, ext.msgType)
		if err != nil {
			t.Fatalf("reconstructDownloadable failed: %v", err)
		}
		if _, ok := dl.(*waE2E.ImageMessage); !ok {
			t.Fatalf("expected *waE2E.ImageMessage, got %T", dl)
		}
	})

	t.Run("ptt audio", func(t *testing.T) {
		raw := &waE2E.Message{
			AudioMessage: &waE2E.AudioMessage{
				DirectPath:    proto.String("/v/t62.7117-24/aud"),
				MediaKey:      mediaKey,
				FileEncSHA256: encHash,
				FileSHA256:    shaHash,
				FileLength:    proto.Uint64(4321),
				Mimetype:      proto.String("audio/ogg; codecs=opus"),
				Seconds:       proto.Uint32(17),
				PTT:           proto.Bool(true),
			},
		}
		ext := extractMessageContent(raw, false)
		if ext.msgType != "audio" || ext.body != "[nota de voz 17s]" {
			t.Fatalf("unexpected ptt audio: %+v", ext)
		}
		if ext.mediaMeta == nil || !ext.mediaMeta.PTT || ext.mediaMeta.Seconds != 17 {
			t.Fatalf("unexpected ptt meta: %+v", ext.mediaMeta)
		}
		dl, err := reconstructDownloadable(ext.mediaMeta, ext.msgType)
		if err != nil {
			t.Fatalf("reconstructDownloadable failed: %v", err)
		}
		if _, ok := dl.(*waE2E.AudioMessage); !ok {
			t.Fatalf("expected *waE2E.AudioMessage, got %T", dl)
		}
	})

	t.Run("ptv circular video", func(t *testing.T) {
		raw := &waE2E.Message{
			PtvMessage: &waE2E.VideoMessage{
				DirectPath: proto.String("/v/t62.7161-24/ptv"),
				MediaKey:   mediaKey,
				Mimetype:   proto.String("video/mp4"),
				Seconds:    proto.Uint32(9),
			},
		}
		ext := extractMessageContent(raw, false)
		if ext.msgType != "video" || ext.body != "[nota de vídeo]" || ext.mediaMeta == nil || ext.mediaMeta.Seconds != 9 {
			t.Fatalf("unexpected ptv video: %+v", ext)
		}
	})

	t.Run("document and sticker", func(t *testing.T) {
		doc := &waE2E.Message{
			DocumentMessage: &waE2E.DocumentMessage{
				DirectPath: proto.String("/v/doc"),
				MediaKey:   mediaKey,
				Mimetype:   proto.String("application/pdf"),
				FileName:   proto.String("boleto.pdf"),
				Caption:    proto.String("vence amanhã"),
			},
		}
		extDoc := extractMessageContent(doc, false)
		if extDoc.msgType != "document" || extDoc.mediaFilename != "boleto.pdf" || extDoc.mediaMeta == nil || !extDoc.mediaMeta.IsDownloadable() {
			t.Fatalf("unexpected doc: %+v", extDoc)
		}
		if _, err := reconstructDownloadable(extDoc.mediaMeta, "document"); err != nil {
			t.Fatalf("reconstruct doc failed: %v", err)
		}

		stk := &waE2E.Message{
			StickerMessage: &waE2E.StickerMessage{
				DirectPath: proto.String("/v/stk"),
				MediaKey:   mediaKey,
				Mimetype:   proto.String("image/webp"),
				Width:      proto.Uint32(512),
				Height:     proto.Uint32(512),
			},
		}
		extStk := extractMessageContent(stk, false)
		if extStk.msgType != "sticker" || extStk.mediaMeta == nil || !extStk.mediaMeta.IsDownloadable() {
			t.Fatalf("unexpected sticker: %+v", extStk)
		}
		if _, err := reconstructDownloadable(extStk.mediaMeta, "sticker"); err != nil {
			t.Fatalf("reconstruct sticker failed: %v", err)
		}
	})

	t.Run("poll formatting", func(t *testing.T) {
		poll := &waE2E.Message{
			PollCreationMessageV3: &waE2E.PollCreationMessage{
				Name: proto.String("Almoço hoje?"),
				Options: []*waE2E.PollCreationMessage_Option{
					{OptionName: proto.String("Pizza")},
					{OptionName: proto.String("Sushi")},
				},
			},
		}
		ext := extractMessageContent(poll, false)
		if ext.msgType != "poll" || ext.body != "[enquete: Almoço hoje?] (Pizza | Sushi)" {
			t.Fatalf("unexpected poll: %+v", ext)
		}
	})
}

func TestParseHelpers(t *testing.T) {
	mute, dur, _, err := parseMuteDuration("8h")
	if err != nil || !mute || dur != 8*time.Hour {
		t.Fatalf("parseMuteDuration(8h) = %v, %v, %v", mute, dur, err)
	}
	mute, dur, _, err = parseMuteDuration("1s")
	if err != nil || !mute || dur != 7*24*time.Hour {
		t.Fatalf("parseMuteDuration(1s) = %v, %v, %v", mute, dur, err)
	}
	mute, dur, _, err = parseMuteDuration("sempre")
	if err != nil || !mute || dur != 0 {
		t.Fatalf("parseMuteDuration(sempre) = %v, %v, %v", mute, dur, err)
	}
	mute, dur, _, err = parseMuteDuration("desativar")
	if err != nil || mute || dur != 0 {
		t.Fatalf("parseMuteDuration(desativar) = %v, %v, %v", mute, dur, err)
	}
	if _, _, _, err := parseMuteDuration("invalido"); err == nil {
		t.Fatalf("expected error for invalid mute duration")
	}

	dt, _, err := parseDisappearingTimer("off")
	if err != nil || dt != whatsmeow.DisappearingTimerOff {
		t.Fatalf("parseDisappearingTimer(off) = %v, %v", dt, err)
	}
	dt, _, err = parseDisappearingTimer("24h")
	if err != nil || dt != whatsmeow.DisappearingTimer24Hours {
		t.Fatalf("parseDisappearingTimer(24h) = %v, %v", dt, err)
	}
	dt, _, err = parseDisappearingTimer("7d")
	if err != nil || dt != whatsmeow.DisappearingTimer7Days {
		t.Fatalf("parseDisappearingTimer(7d) = %v, %v", dt, err)
	}
	dt, _, err = parseDisappearingTimer("90d")
	if err != nil || dt != whatsmeow.DisappearingTimer90Days {
		t.Fatalf("parseDisappearingTimer(90d) = %v, %v", dt, err)
	}

	if got := extractInviteCode("https://chat.whatsapp.com/AbCdEf12345?mode=ac"); got != "AbCdEf12345" {
		t.Fatalf("extractInviteCode got %q", got)
	}
	if got := extractInviteCode("AbCdEf12345"); got != "AbCdEf12345" {
		t.Fatalf("extractInviteCode raw got %q", got)
	}

	if _, err := reconstructDownloadable(&localstore.MediaMeta{}, "image"); err == nil {
		t.Fatalf("expected error for non-downloadable MediaMeta")
	}
}

func TestResolveIsOnWhatsAppJID(t *testing.T) {
	d := &Daemon{}
	ctx := context.Background()

	// LID em item.JID + PN em item.PhoneNumber -> canoniza para @s.whatsapp.net e extrai telefone real
	lidJID, _ := types.ParseJID("10000000000001@lid")
	pnJID, _ := types.ParseJID("5511900000001@s.whatsapp.net")
	jidStr, phone := d.resolveIsOnWhatsAppJID(ctx, types.IsOnWhatsAppResponse{
		Query:       "+5511900000001",
		JID:         lidJID,
		PhoneNumber: pnJID,
		IsIn:        true,
	}, "5511900000001")
	if jidStr != "5511900000001@s.whatsapp.net" || phone != "5511900000001" {
		t.Fatalf("LID+PN: got jid=%q phone=%q", jidStr, phone)
	}

	// LID sem PhoneNumber e sem cache LID->PN -> não vaza dígitos do LID como telefone; usa fallback da consulta
	jidStr, phone = d.resolveIsOnWhatsAppJID(ctx, types.IsOnWhatsAppResponse{
		Query: "+5511900000001",
		JID:   lidJID,
		IsIn:  true,
	}, "5511900000001")
	if jidStr != "10000000000001@lid" || phone != "5511900000001" {
		t.Fatalf("LID-only fallback: got jid=%q phone=%q", jidStr, phone)
	}

	// PN direto em item.JID
	jidStr, phone = d.resolveIsOnWhatsAppJID(ctx, types.IsOnWhatsAppResponse{
		Query: "+5511900000001",
		JID:   pnJID,
		IsIn:  true,
	}, "5511900000001")
	if jidStr != "5511900000001@s.whatsapp.net" || phone != "5511900000001" {
		t.Fatalf("PN-only: got jid=%q phone=%q", jidStr, phone)
	}
}
