package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestNormalizeAndMatchBRPhone(t *testing.T) {
	if !PhoneMatchesExact("5511987654321", "+55 (11) 98765-4321") {
		t.Fatal("esperava match exato com máscara BR")
	}
	if !PhoneMatchesExact("551987654321", "19987654321") {
		t.Fatal("esperava match com 9o dígito BR (12 vs 13 dígitos)")
	}
	if !PhoneMatchesExact("5519987654321", "551987654321") {
		t.Fatal("esperava match inverso do 9o dígito BR")
	}
	if PhoneMatchesExact("5511987654321", "5511911112222") {
		t.Fatal("não deveria dar match em números diferentes")
	}
}

func TestMergeLIDAndResolveStrict(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("abrir banco: %v", err)
	}
	defer db.Close()

	// Mensagem inicial chega via @lid
	err = db.SaveMessage(Message{
		ID:        "m1",
		ChatJID:   "123456@lid",
		SenderJID: "123456@lid",
		Timestamp: 1000,
		MsgType:   "text",
		Body:      "Oi sobre a festa às 14h",
	}, "123456@lid", false, "Dentello", "")
	if err != nil {
		t.Fatalf("salvar msg lid: %v", err)
	}

	// Reação na mensagem enquanto o chat ainda está em @lid
	err = db.UpsertReaction("123456@lid", "m1", "5511999990009@s.whatsapp.net", "Alice", "👍", 1500)
	if err != nil {
		t.Fatalf("salvar reação lid: %v", err)
	}

	// Mensagem seguinte já traz PN mapeado + LID
	err = db.SaveMessage(Message{
		ID:        "m2",
		ChatJID:   "5511999990001@s.whatsapp.net",
		SenderJID: "5511999990001@s.whatsapp.net",
		Timestamp: 2000,
		MsgType:   "text",
		Body:      "Confirmado!",
	}, "123456@lid", false, "Dentello", "")
	if err != nil {
		t.Fatalf("salvar msg pn: %v", err)
	}

	// Ambas as mensagens e a reação devem estar unificadas no JID canônico
	msgs, err := db.GetMessages("5511999990001@s.whatsapp.net", 10, 0)
	if err != nil {
		t.Fatalf("ler msgs: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("esperava 2 mensagens mescladas, veio %d", len(msgs))
	}
	if len(msgs[0].Reactions) != 1 || msgs[0].Reactions[0].Emoji != "👍" {
		t.Fatalf("esperava reação migrada no merge LID, veio %+v", msgs[0].Reactions)
	}

	// Busca por acento e case-insensitive
	err = db.UpsertContact(Contact{
		JID:      "5511999990002@s.whatsapp.net",
		FullName: "João Silva",
	})
	if err != nil {
		t.Fatalf("upsert contato 1: %v", err)
	}
	err = db.UpsertContact(Contact{
		JID:      "5511999990003@s.whatsapp.net",
		FullName: "João Pedro",
	})
	if err != nil {
		t.Fatalf("upsert contato 2: %v", err)
	}

	// Em modo estrito (envio), "joao" deve recusar ambiguidade
	_, err = db.ResolveContact("joao", true)
	var amb *AmbiguousError
	if !errors.As(err, &amb) || len(amb.Candidates) != 2 {
		t.Fatalf("esperava AmbiguousError com 2 opções, veio: %v", err)
	}

	// Em nome único, deve resolver certinho
	cand, err := db.ResolveContact("dentello", true)
	if err != nil {
		t.Fatalf("esperava resolver dentello: %v", err)
	}
	if cand.JID != "5511999990001@s.whatsapp.net" {
		t.Fatalf("JID inesperado: %s", cand.JID)
	}

	// Busca de texto nas mensagens
	found, err := db.SearchMessages("festa", "", 10)
	if err != nil || len(found) != 1 || found[0].ID != "m1" {
		t.Fatalf("busca de mensagens falhou: %v %+v", err, found)
	}
}

func TestMigrateV1ToV2PreservesData(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v1_mensagens.db")

	// Cria um banco exatamente com o schema v1 (sem as 6 novas colunas e sem tabela reactions)
	raw, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)", dbPath))
	if err != nil {
		t.Fatalf("abrir sqlite v1: %v", err)
	}
	raw.SetMaxOpenConns(1)
	v1Schema := `
	CREATE TABLE chats (
		jid TEXT PRIMARY KEY,
		lid_jid TEXT NOT NULL DEFAULT '',
		phone TEXT NOT NULL DEFAULT '',
		name TEXT NOT NULL DEFAULT '',
		push_name TEXT NOT NULL DEFAULT '',
		is_group INTEGER NOT NULL DEFAULT 0,
		last_ts INTEGER NOT NULL DEFAULT 0,
		last_text TEXT NOT NULL DEFAULT '',
		last_from_me INTEGER NOT NULL DEFAULT 0,
		unread_count INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE messages (
		chat_jid TEXT NOT NULL,
		id TEXT NOT NULL,
		sender_jid TEXT NOT NULL DEFAULT '',
		sender_name TEXT NOT NULL DEFAULT '',
		from_me INTEGER NOT NULL DEFAULT 0,
		ts INTEGER NOT NULL DEFAULT 0,
		msg_type TEXT NOT NULL DEFAULT 'text',
		body TEXT NOT NULL DEFAULT '',
		quoted_id TEXT NOT NULL DEFAULT '',
		quoted_body TEXT NOT NULL DEFAULT '',
		media_mime TEXT NOT NULL DEFAULT '',
		media_filename TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (chat_jid, id)
	);
	CREATE TABLE contacts (
		jid TEXT PRIMARY KEY,
		lid_jid TEXT NOT NULL DEFAULT '',
		phone TEXT NOT NULL DEFAULT '',
		full_name TEXT NOT NULL DEFAULT '',
		first_name TEXT NOT NULL DEFAULT '',
		push_name TEXT NOT NULL DEFAULT '',
		business_name TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL DEFAULT 0
	);
	INSERT INTO chats (jid, phone, name, last_ts, last_text, unread_count)
		VALUES ('5511900000099@s.whatsapp.net', '5511900000099', 'Maria', 1700000001, 'Oi v1', 2);
	INSERT INTO contacts (jid, phone, full_name)
		VALUES ('5511900000099@s.whatsapp.net', '5511900000099', 'Maria');
	INSERT INTO messages (chat_jid, id, sender_jid, sender_name, from_me, ts, msg_type, body)
		VALUES ('5511900000099@s.whatsapp.net', 'v1-msg-1', '5511900000099@s.whatsapp.net', 'Maria', 0, 1700000001, 'text', 'Oi v1');
	INSERT INTO messages (chat_jid, id, sender_jid, sender_name, from_me, ts, msg_type, body, media_mime)
		VALUES ('5511900000099@s.whatsapp.net', 'v1-audio-1', '5511900000099@s.whatsapp.net', 'Maria', 0, 1700000002, 'audio', '[nota de voz 8s]', 'audio/ogg');
	`
	if _, err := raw.Exec(v1Schema); err != nil {
		t.Fatalf("criar schema v1: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("fechar v1: %v", err)
	}

	// Abre com store.Open -> deve migrar idempotentemente sem perder nada
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v1->v2 falhou: %v", err)
	}

	chats, msgsCount, contacts, err := db.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if chats != 1 || msgsCount != 2 || contacts != 1 {
		t.Fatalf("esperava stats (1,2,1), veio (%d,%d,%d)", chats, msgsCount, contacts)
	}

	msgs, err := db.GetMessages("5511900000099@s.whatsapp.net", 10, 0)
	if err != nil {
		t.Fatalf("GetMessages pós-migração: %v", err)
	}
	if len(msgs) != 2 || msgs[0].ID != "v1-msg-1" || msgs[0].Body != "Oi v1" {
		t.Fatalf("mensagens v1 corrompidas: %+v", msgs)
	}
	if msgs[1].HasMedia || msgs[1].Edited || msgs[1].Revoked || msgs[1].Transcript != "" {
		t.Fatalf("defaults v2 inesperados na msg v1: %+v", msgs[1])
	}

	// Novos recursos funcionam sobre registros migrados
	if err := db.UpsertReaction("5511900000099@s.whatsapp.net", "v1-msg-1", "me@s.whatsapp.net", "Você", "❤️", 1700000010); err != nil {
		t.Fatalf("UpsertReaction pós-migração: %v", err)
	}
	if err := db.SetMessageTranscript("5511900000099@s.whatsapp.net", "v1-audio-1", "Áudio antigo transcrito"); err != nil {
		t.Fatalf("SetMessageTranscript pós-migração: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close após 1a migração: %v", err)
	}

	// Segunda abertura confirma idempotência total (zero erro de coluna duplicada)
	db2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open idempotente falhou: %v", err)
	}
	defer db2.Close()

	got, err := db2.GetMessageByIDGlobal("v1-msg-1")
	if err != nil {
		t.Fatalf("GetMessageByIDGlobal pós-reabertura: %v", err)
	}
	if len(got.Reactions) != 1 || got.Reactions[0].Emoji != "❤️" {
		t.Fatalf("esperava reação preservada após reabertura, veio %+v", got.Reactions)
	}
}

func TestMediaMetaRoundTripAndConflictPreservation(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	origMeta := &MediaMeta{
		MediaType:     "audio",
		URL:           "https://mmg.whatsapp.net/v/t62.7117-24/abc123",
		DirectPath:    "/v/t62.7117-24/abc123",
		MediaKey:      []byte{1, 2, 3, 4, 5, 6, 7, 8},
		FileEncSHA256: []byte{10, 20, 30, 40},
		FileSHA256:    []byte{50, 60, 70, 80},
		FileLength:    98765,
		MimeType:      "audio/ogg; codecs=opus",
		Filename:      "nota.ogg",
		Caption:       "legenda teste",
		Seconds:       17,
		PTT:           true,
		Width:         640,
		Height:        480,
		ViewOnce:      true,
	}

	chatJID := "120363000000001@g.us"
	err = db.SaveMessage(Message{
		ID:           "media-1",
		ChatJID:      chatJID,
		SenderJID:    "5511988887777@s.whatsapp.net",
		RawSenderJID: "99887766@lid",
		SenderName:   "Carlos",
		Timestamp:    1700000100,
		MsgType:      "audio",
		Body:         "[nota de voz 17s]",
		MediaMeta:    origMeta,
	}, "", true, "Grupo Família", "")
	if err != nil {
		t.Fatalf("SaveMessage media: %v", err)
	}

	got, err := db.GetMessageByID(chatJID, "media-1")
	if err != nil {
		t.Fatalf("GetMessageByID: %v", err)
	}
	if !got.HasMedia || got.MediaMeta == nil || !got.MediaMeta.IsDownloadable() {
		t.Fatalf("esperava HasMedia=true e MediaMeta baixável, veio %+v", got)
	}
	if got.RawSenderJID != "99887766@lid" {
		t.Fatalf("RawSenderJID esperado '99887766@lid', veio %q", got.RawSenderJID)
	}
	if got.MediaSeconds != 17 || !got.IsPTT {
		t.Fatalf("esperava MediaSeconds=17 e IsPTT=true, veio sec=%d ptt=%v", got.MediaSeconds, got.IsPTT)
	}
	if got.MediaMeta.MediaType != origMeta.MediaType ||
		got.MediaMeta.URL != origMeta.URL ||
		got.MediaMeta.DirectPath != origMeta.DirectPath ||
		!bytes.Equal(got.MediaMeta.MediaKey, origMeta.MediaKey) ||
		!bytes.Equal(got.MediaMeta.FileEncSHA256, origMeta.FileEncSHA256) ||
		!bytes.Equal(got.MediaMeta.FileSHA256, origMeta.FileSHA256) ||
		got.MediaMeta.FileLength != origMeta.FileLength ||
		got.MediaMeta.MimeType != origMeta.MimeType ||
		got.MediaMeta.Filename != origMeta.Filename ||
		got.MediaMeta.Caption != origMeta.Caption ||
		got.MediaMeta.Seconds != origMeta.Seconds ||
		got.MediaMeta.PTT != origMeta.PTT ||
		got.MediaMeta.Width != origMeta.Width ||
		got.MediaMeta.Height != origMeta.Height ||
		got.MediaMeta.ViewOnce != origMeta.ViewOnce {
		t.Fatalf("MediaMeta round-trip divergiu:\nesperado: %+v\nveio:     %+v", origMeta, got.MediaMeta)
	}

	// Verifica que JSON expõe campos limpos e oculta media_key/media_json internos
	rawJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	js := string(rawJSON)
	for _, want := range []string{`"has_media":true`, `"media_seconds":17`, `"is_ptt":true`, `"raw_sender_jid":"99887766@lid"`} {
		if !strings.Contains(js, want) {
			t.Fatalf("esperava %s no JSON, veio: %s", want, js)
		}
	}
	for _, forbid := range []string{`"media_key"`, `"file_enc_sha256"`, `"direct_path"`, `"media_json"`} {
		if strings.Contains(js, forbid) {
			t.Fatalf("campo interno %s não deveria vazar no JSON: %s", forbid, js)
		}
	}

	// Cache de media_path e transcript + preservação no ON CONFLICT
	if err := db.SetMessageMediaPath(chatJID, "media-1", "/tmp/cache/media-1.ogg"); err != nil {
		t.Fatalf("SetMessageMediaPath: %v", err)
	}
	if err := db.SetMessageTranscript(chatJID, "media-1", "Oi, tudo bem?"); err != nil {
		t.Fatalf("SetMessageTranscript: %v", err)
	}

	// Re-salvar sem media_meta/media_path/transcript (como um replay de HistorySync) deve preservar tudo
	err = db.SaveMessage(Message{
		ID:        "media-1",
		ChatJID:   chatJID,
		SenderJID: "5511988887777@s.whatsapp.net",
		Timestamp: 1700000100,
		MsgType:   "audio",
		Body:      "[nota de voz 17s]",
	}, "", true, "Grupo Família", "")
	if err != nil {
		t.Fatalf("SaveMessage replay: %v", err)
	}

	afterReplay, err := db.GetMessageByID(chatJID, "media-1")
	if err != nil {
		t.Fatalf("GetMessageByID pós-replay: %v", err)
	}
	if afterReplay.MediaMeta == nil || afterReplay.MediaPath != "/tmp/cache/media-1.ogg" || afterReplay.Transcript != "Oi, tudo bem?" || afterReplay.RawSenderJID != "99887766@lid" {
		t.Fatalf("ON CONFLICT perdeu dados existentes: %+v", afterReplay)
	}
}

func TestGetMessageByIDGlobal(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	_ = db.SaveMessage(Message{
		ID:        "unique-1",
		ChatJID:   "5511911111111@s.whatsapp.net",
		SenderJID: "5511911111111@s.whatsapp.net",
		Timestamp: 1000,
		MsgType:   "text",
		Body:      "Só existe aqui",
	}, "", false, "Ana", "")

	_ = db.SaveMessage(Message{
		ID:        "dup-1",
		ChatJID:   "5511911111111@s.whatsapp.net",
		SenderJID: "5511911111111@s.whatsapp.net",
		Timestamp: 2000,
		MsgType:   "text",
		Body:      "Cópia chat A",
	}, "", false, "Ana", "")

	_ = db.SaveMessage(Message{
		ID:        "dup-1",
		ChatJID:   "5511922222222@s.whatsapp.net",
		SenderJID: "5511922222222@s.whatsapp.net",
		Timestamp: 2001,
		MsgType:   "text",
		Body:      "Cópia chat B",
	}, "", false, "Bruno", "")

	// Match único via GetMessageByIDGlobal e via GetMessageByID("", ...)
	m, err := db.GetMessageByIDGlobal("unique-1")
	if err != nil {
		t.Fatalf("GetMessageByIDGlobal unique-1: %v", err)
	}
	if m.ChatJID != "5511911111111@s.whatsapp.net" || m.ChatName != "Ana" {
		t.Fatalf("mensagem inesperada: %+v", m)
	}

	m2, err := db.GetMessageByID("", "unique-1")
	if err != nil || m2.ID != "unique-1" {
		t.Fatalf("GetMessageByID com chatJID vazio falhou: %v %+v", err, m2)
	}

	// ID inexistente -> ErrMessageNotFound (que também casa com ErrNotFound)
	_, err = db.GetMessageByIDGlobal("nao-existe")
	if !errors.Is(err, ErrMessageNotFound) || !errors.Is(err, ErrNotFound) {
		t.Fatalf("esperava ErrMessageNotFound/ErrNotFound, veio: %v", err)
	}

	// ID duplicado em 2 chats -> AmbiguousError com 2 candidatos
	_, err = db.GetMessageByIDGlobal("dup-1")
	var amb *AmbiguousError
	if !errors.As(err, &amb) || !errors.Is(err, ErrAmbiguous) || len(amb.Candidates) != 2 {
		t.Fatalf("esperava AmbiguousError com 2 candidatos, veio: %v", err)
	}
}

func TestUpsertReactionAddReplaceDelete(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	chatJID := "120363000000002@g.us"
	_ = db.UpsertContact(Contact{
		JID:      "5511933333333@s.whatsapp.net",
		FullName: "Paula",
	})
	_ = db.SaveMessage(Message{
		ID:        "r-msg-1",
		ChatJID:   chatJID,
		SenderJID: "5511944444444@s.whatsapp.net",
		Timestamp: 1000,
		MsgType:   "text",
		Body:      "Churrasco sábado!",
	}, "", true, "Amigos", "")

	// Adiciona duas reações (uma sem senderName para testar LookupDisplayName)
	if err := db.UpsertReaction(chatJID, "r-msg-1", "5511933333333@s.whatsapp.net", "", "👍", 1010); err != nil {
		t.Fatalf("add reaction 1: %v", err)
	}
	if err := db.UpsertReaction(chatJID, "r-msg-1", "5511944444444@s.whatsapp.net", "Lucas", "❤️", 1020); err != nil {
		t.Fatalf("add reaction 2: %v", err)
	}

	msgs, err := db.GetMessages(chatJID, 10, 0)
	if err != nil {
		t.Fatalf("GetMessages: %v", err)
	}
	if len(msgs) != 1 || len(msgs[0].Reactions) != 2 {
		t.Fatalf("esperava 2 reações em GetMessages, veio %+v", msgs)
	}
	if msgs[0].Reactions[0].Emoji != "👍" || msgs[0].Reactions[0].SenderName != "Paula" {
		t.Fatalf("esperava reação 👍 da Paula, veio %+v", msgs[0].Reactions[0])
	}

	// Substitui reação da Paula: 👍 -> 🔥
	if err := db.UpsertReaction(chatJID, "r-msg-1", "5511933333333@s.whatsapp.net", "Paula", "🔥", 1030); err != nil {
		t.Fatalf("replace reaction: %v", err)
	}
	reacs, err := db.GetReactions(chatJID, "r-msg-1")
	if err != nil || len(reacs) != 2 {
		t.Fatalf("esperava 2 reações após replace, veio %v %+v", err, reacs)
	}
	foundFire := false
	for _, r := range reacs {
		if r.SenderJID == "5511933333333@s.whatsapp.net" && r.Emoji == "🔥" {
			foundFire = true
		}
	}
	if !foundFire {
		t.Fatalf("esperava reação atualizada para 🔥, veio %+v", reacs)
	}

	// Remove reação da Paula passando emoji vazio
	if err := db.UpsertReaction(chatJID, "r-msg-1", "5511933333333@s.whatsapp.net", "", "", 1040); err != nil {
		t.Fatalf("delete reaction: %v", err)
	}
	found, err := db.SearchMessages("churrasco", chatJID, 10)
	if err != nil || len(found) != 1 {
		t.Fatalf("SearchMessages: %v %+v", err, found)
	}
	if len(found[0].Reactions) != 1 || found[0].Reactions[0].Emoji != "❤️" {
		t.Fatalf("esperava apenas ❤️ após remoção, veio %+v", found[0].Reactions)
	}
}

func TestMarkMessageEditedAndRevoked(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	chatJID := "5511955555555@s.whatsapp.net"
	_ = db.SaveMessage(Message{
		ID:        "e1",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 1000,
		MsgType:   "text",
		Body:      "Primeira msg",
	}, "", false, "Diego", "")
	_ = db.SaveMessage(Message{
		ID:        "e2",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 2000,
		MsgType:   "text",
		Body:      "Segunda msg",
	}, "", false, "Diego", "")

	// Editar mensagem antiga NÃO deve sobrescrever chats.last_text
	if err := db.MarkMessageEdited(chatJID, "e1", "Primeira editada"); err != nil {
		t.Fatalf("MarkMessageEdited e1: %v", err)
	}
	chats, err := db.ListChats(10, "", false, false)
	if err != nil || len(chats) != 1 || chats[0].LastText != "Segunda msg" {
		t.Fatalf("chats.last_text não deveria mudar ao editar msg antiga: %+v", chats)
	}

	// Editar última mensagem DEVE atualizar chats.last_text
	if err := db.MarkMessageEdited(chatJID, "e2", "Segunda editada"); err != nil {
		t.Fatalf("MarkMessageEdited e2: %v", err)
	}
	m2, err := db.GetMessageByID(chatJID, "e2")
	if err != nil || !m2.Edited || m2.Body != "Segunda editada" {
		t.Fatalf("esperava e2 editada, veio %v %+v", err, m2)
	}
	chats, err = db.ListChats(10, "", false, false)
	if err != nil || chats[0].LastText != "Segunda editada" {
		t.Fatalf("esperava chats.last_text atualizado para 'Segunda editada', veio %+v", chats)
	}

	// Replay de SaveMessage com Edited=false não pode desfazer edição
	_ = db.SaveMessage(Message{
		ID:        "e2",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 2000,
		MsgType:   "text",
		Body:      "Segunda msg",
	}, "", false, "Diego", "")
	m2After, _ := db.GetMessageByID(chatJID, "e2")
	if !m2After.Edited || m2After.Body != "Segunda editada" {
		t.Fatalf("replay sobrescreveu edição: %+v", m2After)
	}

	// Revogar mensagem com mídia deve limpar media_json e marcar revoked=1 + atualizar last_text
	_ = db.SaveMessage(Message{
		ID:        "e3",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 3000,
		MsgType:   "image",
		Body:      "[imagem] foto sigilosa",
		MediaMeta: &MediaMeta{
			MediaType:  "image",
			DirectPath: "/v/foto",
			MediaKey:   []byte{9, 9, 9},
		},
	}, "", false, "Diego", "")

	if err := db.MarkMessageRevoked(chatJID, "e3"); err != nil {
		t.Fatalf("MarkMessageRevoked e3: %v", err)
	}
	m3, err := db.GetMessageByID(chatJID, "e3")
	if err != nil {
		t.Fatalf("GetMessageByID e3: %v", err)
	}
	if !m3.Revoked || m3.Body != "[mensagem apagada]" || m3.MediaJSON != "" || m3.MediaMeta != nil || m3.HasMedia {
		t.Fatalf("estado revogado inesperado: %+v", m3)
	}
	chats, _ = db.ListChats(10, "", false, false)
	if chats[0].LastText != "[mensagem apagada]" {
		t.Fatalf("esperava last_text '[mensagem apagada]', veio %q", chats[0].LastText)
	}

	// Replay de SaveMessage não pode ressuscitar mensagem revogada nem media_json
	_ = db.SaveMessage(Message{
		ID:        "e3",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 3000,
		MsgType:   "image",
		Body:      "[imagem] foto sigilosa",
		MediaMeta: &MediaMeta{
			MediaType:  "image",
			DirectPath: "/v/foto",
			MediaKey:   []byte{9, 9, 9},
		},
	}, "", false, "Diego", "")
	m3After, _ := db.GetMessageByID(chatJID, "e3")
	if !m3After.Revoked || m3After.Body != "[mensagem apagada]" || m3After.HasMedia || m3After.MediaJSON != "" {
		t.Fatalf("replay ressuscitou mensagem revogada: %+v", m3After)
	}
}

func TestTranscriptSearchUnreadAndOldestMessage(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "mensagens.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	chatJID := "5511966666666@s.whatsapp.net"
	_ = db.SaveMessage(Message{
		ID:        "old-1",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 500,
		MsgType:   "text",
		Body:      "Primeira conversa",
	}, "", false, "Carla", "")
	_ = db.SaveMessage(Message{
		ID:        "aud-1",
		ChatJID:   chatJID,
		SenderJID: chatJID,
		Timestamp: 1500,
		MsgType:   "audio",
		Body:      "[nota de voz 12s]",
		MediaMeta: &MediaMeta{
			MediaType:  "audio",
			DirectPath: "/v/aud-1",
			MediaKey:   []byte{1, 2, 3},
			Seconds:    12,
			PTT:        true,
		},
	}, "", false, "Carla", "")

	// Transcrição + busca por acento/case-insensitive no transcript
	if err := db.SetMessageTranscript(chatJID, "aud-1", "Precisamos revisar a documentação da reunião amanhã"); err != nil {
		t.Fatalf("SetMessageTranscript: %v", err)
	}
	_ = db.UpsertReaction(chatJID, "aud-1", "me@s.whatsapp.net", "Você", "✅", 1600)

	hits, err := db.SearchMessages("documentacao", "", 10)
	if err != nil {
		t.Fatalf("SearchMessages transcript: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != "aud-1" || !hits[0].HasMedia || len(hits[0].Reactions) != 1 {
		t.Fatalf("busca no transcript falhou: %+v", hits)
	}
	if !strings.Contains(hits[0].Transcript, "documentação") {
		t.Fatalf("transcript ausente no resultado da busca: %+v", hits[0])
	}

	// Unread count
	if err := db.SetChatUnread(chatJID, 4); err != nil {
		t.Fatalf("SetChatUnread: %v", err)
	}
	unreadChats, err := db.ListChats(10, "", false, true)
	if err != nil || len(unreadChats) != 1 || unreadChats[0].UnreadCount != 4 {
		t.Fatalf("esperava 1 chat com 4 não lidas, veio %v %+v", err, unreadChats)
	}
	if err := db.ClearChatUnread(chatJID); err != nil {
		t.Fatalf("ClearChatUnread: %v", err)
	}
	unreadChats, err = db.ListChats(10, "", false, true)
	if err != nil || len(unreadChats) != 0 {
		t.Fatalf("esperava 0 chats não lidos após ClearChatUnread, veio %v %+v", err, unreadChats)
	}

	// GetOldestMessage
	oldest, err := db.GetOldestMessage(chatJID)
	if err != nil {
		t.Fatalf("GetOldestMessage: %v", err)
	}
	if oldest.ID != "old-1" || oldest.Timestamp != 500 {
		t.Fatalf("esperava old-1 (ts=500), veio %+v", oldest)
	}
	_, err = db.GetOldestMessage("5511900000000@s.whatsapp.net")
	if !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("esperava ErrMessageNotFound em chat vazio, veio %v", err)
	}
}
