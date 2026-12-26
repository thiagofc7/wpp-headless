package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	_ "modernc.org/sqlite"
)

type notFoundError struct {
	msg string
}

func (e notFoundError) Error() string { return e.msg }
func (e notFoundError) Unwrap() error { return ErrNotFound }

var (
	ErrNotFound        = errors.New("contato ou conversa não encontrado")
	ErrMessageNotFound = notFoundError{msg: "mensagem não encontrada"}
	ErrAmbiguous       = errors.New("mais de um contato encontrado")
)

type MediaMeta struct {
	MediaType     string `json:"media_type,omitempty"`
	URL           string `json:"url,omitempty"`
	DirectPath    string `json:"direct_path,omitempty"`
	MediaKey      []byte `json:"media_key,omitempty"`
	FileEncSHA256 []byte `json:"file_enc_sha256,omitempty"`
	FileSHA256    []byte `json:"file_sha256,omitempty"`
	FileLength    uint64 `json:"file_length,omitempty"`
	MimeType      string `json:"mime_type,omitempty"`
	Filename      string `json:"filename,omitempty"`
	Caption       string `json:"caption,omitempty"`
	Seconds       uint32 `json:"seconds,omitempty"`
	PTT           bool   `json:"ptt,omitempty"`
	Width         uint32 `json:"width,omitempty"`
	Height        uint32 `json:"height,omitempty"`
	ViewOnce      bool   `json:"view_once,omitempty"`
}

func (mm *MediaMeta) IsDownloadable() bool {
	if mm == nil {
		return false
	}
	return (mm.DirectPath != "" || mm.URL != "") && len(mm.MediaKey) > 0
}

type Reaction struct {
	ChatJID     string `json:"chat_jid,omitempty"`
	TargetMsgID string `json:"target_msg_id,omitempty"`
	SenderJID   string `json:"sender_jid"`
	SenderName  string `json:"sender_name,omitempty"`
	Emoji       string `json:"emoji"`
	Timestamp   int64  `json:"ts"`
}

type Chat struct {
	JID         string `json:"jid"`
	LIDJID      string `json:"lid_jid,omitempty"`
	Phone       string `json:"phone,omitempty"`
	Name        string `json:"name"`
	PushName    string `json:"push_name,omitempty"`
	IsGroup     bool   `json:"is_group"`
	LastTS      int64  `json:"last_ts"`
	LastText    string `json:"last_text"`
	LastFromMe  bool   `json:"last_from_me"`
	UnreadCount int    `json:"unread_count"`
}

type Message struct {
	ID            string     `json:"id"`
	ChatJID       string     `json:"chat_jid"`
	ChatName      string     `json:"chat_name,omitempty"`
	SenderJID     string     `json:"sender_jid"`
	RawSenderJID  string     `json:"raw_sender_jid,omitempty"`
	SenderName    string     `json:"sender_name"`
	FromMe        bool       `json:"from_me"`
	Timestamp     int64      `json:"ts"`
	MsgType       string     `json:"msg_type"`
	Body          string     `json:"body"`
	QuotedID      string     `json:"quoted_id,omitempty"`
	QuotedBody    string     `json:"quoted_body,omitempty"`
	MediaMime     string     `json:"media_mime,omitempty"`
	MediaFilename string     `json:"media_filename,omitempty"`
	MediaMeta     *MediaMeta `json:"-"`
	MediaJSON     string     `json:"-"`
	HasMedia      bool       `json:"has_media,omitempty"`
	MediaPath     string     `json:"media_path,omitempty"`
	MediaSeconds  uint32     `json:"media_seconds,omitempty"`
	IsPTT         bool       `json:"is_ptt,omitempty"`
	Transcript    string     `json:"transcript,omitempty"`
	Edited        bool       `json:"edited,omitempty"`
	Revoked       bool       `json:"revoked,omitempty"`
	Reactions     []Reaction `json:"reactions,omitempty"`
}

type Contact struct {
	JID          string `json:"jid"`
	LIDJID       string `json:"lid_jid,omitempty"`
	Phone        string `json:"phone,omitempty"`
	FullName     string `json:"full_name,omitempty"`
	FirstName    string `json:"first_name,omitempty"`
	PushName     string `json:"push_name,omitempty"`
	BusinessName string `json:"business_name,omitempty"`
}

type Candidate struct {
	JID     string `json:"jid"`
	Phone   string `json:"phone,omitempty"`
	Name    string `json:"name"`
	IsGroup bool   `json:"is_group"`
	LastTS  int64  `json:"last_ts,omitempty"`
	Source  string `json:"source"`
}

type AmbiguousError struct {
	Query      string
	Candidates []Candidate
}

func (e *AmbiguousError) Error() string {
	if len(e.Candidates) > 0 && e.Candidates[0].Source == "message" {
		return fmt.Sprintf("mensagem ambígua %q encontrada em %d conversas (informe --contato)", e.Query, len(e.Candidates))
	}
	return fmt.Sprintf("contato ambíguo para %q (%d opções)", e.Query, len(e.Candidates))
}

func (e *AmbiguousError) Unwrap() error {
	return ErrAmbiguous
}

type DB struct {
	sql *sql.DB
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("criar diretório do banco: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("abrir sqlite: %w", err)
	}
	conn.SetMaxOpenConns(1)
	db := &DB{sql: conn}
	if err := db.migrate(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return db, nil
}

func (d *DB) Close() error {
	if d == nil || d.sql == nil {
		return nil
	}
	_, _ = d.sql.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`)
	return d.sql.Close()
}

const messageSelectCols = `id, chat_jid, sender_jid, raw_sender_jid, sender_name, from_me, ts, msg_type, body, quoted_id, quoted_body, media_mime, media_filename, media_json, media_path, transcript, edited, revoked`

func scanMessageFields(m *Message, fromMe, edited, revoked *int) []any {
	return []any{
		&m.ID, &m.ChatJID, &m.SenderJID, &m.RawSenderJID, &m.SenderName,
		fromMe, &m.Timestamp, &m.MsgType, &m.Body, &m.QuotedID, &m.QuotedBody,
		&m.MediaMime, &m.MediaFilename, &m.MediaJSON, &m.MediaPath,
		&m.Transcript, edited, revoked,
	}
}

func hydrateMessage(m *Message, fromMe, edited, revoked int) {
	m.FromMe = fromMe == 1
	m.Edited = edited == 1
	m.Revoked = revoked == 1
	if m.MediaJSON != "" {
		var mm MediaMeta
		if err := json.Unmarshal([]byte(m.MediaJSON), &mm); err == nil {
			m.MediaMeta = &mm
			m.MediaSeconds = mm.Seconds
			m.IsPTT = mm.PTT
		}
	}
	if !m.Revoked {
		if m.MediaMeta != nil && (m.MediaMeta.DirectPath != "" || m.MediaMeta.URL != "") {
			m.HasMedia = true
		} else if m.MediaPath != "" {
			m.HasMedia = true
		}
	}
}

func (d *DB) migrate() error {
	schema := `
	CREATE TABLE IF NOT EXISTS chats (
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
	CREATE INDEX IF NOT EXISTS idx_chats_last_ts ON chats(last_ts DESC);
	CREATE INDEX IF NOT EXISTS idx_chats_lid ON chats(lid_jid);
	CREATE INDEX IF NOT EXISTS idx_chats_phone ON chats(phone);

	CREATE TABLE IF NOT EXISTS messages (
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
		media_json TEXT NOT NULL DEFAULT '',
		media_path TEXT NOT NULL DEFAULT '',
		transcript TEXT NOT NULL DEFAULT '',
		edited INTEGER NOT NULL DEFAULT 0,
		revoked INTEGER NOT NULL DEFAULT 0,
		raw_sender_jid TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (chat_jid, id)
	);
	CREATE INDEX IF NOT EXISTS idx_messages_chat_ts ON messages(chat_jid, ts DESC);
	CREATE INDEX IF NOT EXISTS idx_messages_ts ON messages(ts DESC);
	CREATE INDEX IF NOT EXISTS idx_messages_id ON messages(id);

	CREATE TABLE IF NOT EXISTS reactions (
		chat_jid TEXT NOT NULL,
		target_msg_id TEXT NOT NULL,
		sender_jid TEXT NOT NULL,
		sender_name TEXT NOT NULL DEFAULT '',
		emoji TEXT NOT NULL,
		ts INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (chat_jid, target_msg_id, sender_jid)
	);
	CREATE INDEX IF NOT EXISTS idx_reactions_target ON reactions(chat_jid, target_msg_id);

	CREATE TABLE IF NOT EXISTS contacts (
		jid TEXT PRIMARY KEY,
		lid_jid TEXT NOT NULL DEFAULT '',
		phone TEXT NOT NULL DEFAULT '',
		full_name TEXT NOT NULL DEFAULT '',
		first_name TEXT NOT NULL DEFAULT '',
		push_name TEXT NOT NULL DEFAULT '',
		business_name TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_contacts_phone ON contacts(phone);
	CREATE INDEX IF NOT EXISTS idx_contacts_lid ON contacts(lid_jid);
	`
	if _, err := d.sql.Exec(schema); err != nil {
		return err
	}

	// Idempotent column migrations for existing v1 databases (e.g. live mensagens.db).
	// Read all PRAGMA rows and close the cursor BEFORE running any ALTER TABLE (MaxOpenConns=1).
	rows, err := d.sql.Query(`PRAGMA table_info(messages)`)
	if err != nil {
		return fmt.Errorf("inspecionar colunas de messages: %w", err)
	}
	existingCols := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("ler PRAGMA table_info(messages): %w", err)
		}
		existingCols[strings.ToLower(name)] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	colMigrations := []struct {
		col string
		ddl string
	}{
		{"media_json", `ALTER TABLE messages ADD COLUMN media_json TEXT NOT NULL DEFAULT ''`},
		{"media_path", `ALTER TABLE messages ADD COLUMN media_path TEXT NOT NULL DEFAULT ''`},
		{"transcript", `ALTER TABLE messages ADD COLUMN transcript TEXT NOT NULL DEFAULT ''`},
		{"edited", `ALTER TABLE messages ADD COLUMN edited INTEGER NOT NULL DEFAULT 0`},
		{"revoked", `ALTER TABLE messages ADD COLUMN revoked INTEGER NOT NULL DEFAULT 0`},
		{"raw_sender_jid", `ALTER TABLE messages ADD COLUMN raw_sender_jid TEXT NOT NULL DEFAULT ''`},
	}
	for _, m := range colMigrations {
		if !existingCols[m.col] {
			if _, err := d.sql.Exec(m.ddl); err != nil {
				return fmt.Errorf("migrar coluna messages.%s: %w", m.col, err)
			}
		}
	}
	return nil
}

func (d *DB) Stats() (chats int, messages int, contacts int, err error) {
	if err = d.sql.QueryRow(`SELECT COUNT(*) FROM chats WHERE jid NOT LIKE '%@broadcast' AND jid NOT LIKE '%@newsletter'`).Scan(&chats); err != nil {
		return
	}
	if err = d.sql.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&messages); err != nil {
		return
	}
	if err = d.sql.QueryRow(`SELECT COUNT(*) FROM contacts`).Scan(&contacts); err != nil {
		return
	}
	return
}

// MergeLIDChat moves messages and metadata from an old @lid chat row into the canonical @s.whatsapp.net chat row.
func (d *DB) MergeLIDChat(lidJID, pnJID string) error {
	if lidJID == "" || pnJID == "" || lidJID == pnJID {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var oldName, oldPush, oldLastText string
	var oldLastTS, oldUnread int64
	var oldFromMe int
	err = tx.QueryRow(`SELECT name, push_name, last_ts, last_text, last_from_me, unread_count FROM chats WHERE jid = ?`, lidJID).
		Scan(&oldName, &oldPush, &oldLastTS, &oldLastText, &oldFromMe, &oldUnread)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	phone := PhoneFromJID(pnJID)
	now := time.Now().Unix()

	_, err = tx.Exec(`
		INSERT INTO chats (jid, lid_jid, phone, name, push_name, is_group, last_ts, last_text, last_from_me, unread_count, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			lid_jid = CASE WHEN excluded.lid_jid != '' THEN excluded.lid_jid ELSE chats.lid_jid END,
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE chats.phone END,
			name = CASE WHEN chats.name = '' THEN excluded.name ELSE chats.name END,
			push_name = CASE WHEN chats.push_name = '' THEN excluded.push_name ELSE chats.push_name END,
			last_ts = CASE WHEN excluded.last_ts > chats.last_ts THEN excluded.last_ts ELSE chats.last_ts END,
			last_text = CASE WHEN excluded.last_ts > chats.last_ts THEN excluded.last_text ELSE chats.last_text END,
			last_from_me = CASE WHEN excluded.last_ts > chats.last_ts THEN excluded.last_from_me ELSE chats.last_from_me END,
			unread_count = MAX(chats.unread_count, excluded.unread_count),
			updated_at = excluded.updated_at
	`, pnJID, lidJID, phone, oldName, oldPush, oldLastTS, oldLastText, oldFromMe, oldUnread, now)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`UPDATE OR IGNORE messages SET chat_jid = ? WHERE chat_jid = ?`, pnJID, lidJID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM messages WHERE chat_jid = ?`, lidJID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE OR IGNORE reactions SET chat_jid = ? WHERE chat_jid = ?`, pnJID, lidJID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM reactions WHERE chat_jid = ?`, lidJID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM chats WHERE jid = ?`, lidJID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) UpsertChat(c Chat) error {
	if c.JID == "" {
		return nil
	}
	if c.Phone == "" && !c.IsGroup {
		c.Phone = PhoneFromJID(c.JID)
	}
	if c.LIDJID != "" && !c.IsGroup && strings.HasSuffix(c.JID, "@s.whatsapp.net") {
		_ = d.MergeLIDChat(c.LIDJID, c.JID)
	}
	now := time.Now().Unix()
	isGroup := 0
	if c.IsGroup {
		isGroup = 1
	}
	fromMe := 0
	if c.LastFromMe {
		fromMe = 1
	}
	_, err := d.sql.Exec(`
		INSERT INTO chats (jid, lid_jid, phone, name, push_name, is_group, last_ts, last_text, last_from_me, unread_count, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			lid_jid = CASE WHEN excluded.lid_jid != '' THEN excluded.lid_jid ELSE chats.lid_jid END,
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE chats.phone END,
			name = CASE WHEN excluded.name != '' THEN excluded.name ELSE chats.name END,
			push_name = CASE WHEN excluded.push_name != '' THEN excluded.push_name ELSE chats.push_name END,
			is_group = CASE WHEN excluded.is_group = 1 THEN 1 ELSE chats.is_group END,
			last_ts = CASE WHEN excluded.last_ts >= chats.last_ts AND excluded.last_ts > 0 THEN excluded.last_ts ELSE chats.last_ts END,
			last_text = CASE WHEN excluded.last_ts >= chats.last_ts AND excluded.last_text != '' THEN excluded.last_text ELSE chats.last_text END,
			last_from_me = CASE WHEN excluded.last_ts >= chats.last_ts AND excluded.last_ts > 0 THEN excluded.last_from_me ELSE chats.last_from_me END,
			unread_count = CASE WHEN excluded.unread_count > 0 THEN excluded.unread_count ELSE chats.unread_count END,
			updated_at = excluded.updated_at
	`, c.JID, c.LIDJID, c.Phone, c.Name, c.PushName, isGroup, c.LastTS, c.LastText, fromMe, c.UnreadCount, now)
	return err
}

func (d *DB) UpsertContact(c Contact) error {
	if c.JID == "" {
		return nil
	}
	if c.Phone == "" {
		c.Phone = PhoneFromJID(c.JID)
	}
	now := time.Now().Unix()
	_, err := d.sql.Exec(`
		INSERT INTO contacts (jid, lid_jid, phone, full_name, first_name, push_name, business_name, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(jid) DO UPDATE SET
			lid_jid = CASE WHEN excluded.lid_jid != '' THEN excluded.lid_jid ELSE contacts.lid_jid END,
			phone = CASE WHEN excluded.phone != '' THEN excluded.phone ELSE contacts.phone END,
			full_name = CASE WHEN excluded.full_name != '' THEN excluded.full_name ELSE contacts.full_name END,
			first_name = CASE WHEN excluded.first_name != '' THEN excluded.first_name ELSE contacts.first_name END,
			push_name = CASE WHEN excluded.push_name != '' THEN excluded.push_name ELSE contacts.push_name END,
			business_name = CASE WHEN excluded.business_name != '' THEN excluded.business_name ELSE contacts.business_name END,
			updated_at = excluded.updated_at
	`, c.JID, c.LIDJID, c.Phone, c.FullName, c.FirstName, c.PushName, c.BusinessName, now)
	if err != nil {
		return err
	}

	bestName := BestContactName(c)
	if bestName != "" {
		_, _ = d.sql.Exec(`
			UPDATE chats SET
				name = CASE WHEN ? != '' THEN ? ELSE name END,
				push_name = CASE WHEN ? != '' THEN ? ELSE push_name END
			WHERE jid = ? OR (lid_jid != '' AND lid_jid = ?)
		`, c.FullName, c.FullName, c.PushName, c.PushName, c.JID, c.LIDJID)
	}
	return nil
}

func (d *DB) SaveMessage(m Message, chatLID string, isGroup bool, chatName string, pushName string) error {
	if m.ChatJID == "" || m.ID == "" {
		return nil
	}
	if chatLID != "" && !isGroup && strings.HasSuffix(m.ChatJID, "@s.whatsapp.net") {
		_ = d.MergeLIDChat(chatLID, m.ChatJID)
	}
	fromMe := 0
	if m.FromMe {
		fromMe = 1
	}
	edited := 0
	if m.Edited {
		edited = 1
	}
	revoked := 0
	if m.Revoked {
		revoked = 1
	}

	mediaJSON := m.MediaJSON
	if m.MediaMeta != nil {
		metaCopy := *m.MediaMeta
		if metaCopy.Seconds == 0 && m.MediaSeconds > 0 {
			metaCopy.Seconds = m.MediaSeconds
		}
		if !metaCopy.PTT && m.IsPTT {
			metaCopy.PTT = true
		}
		if metaCopy.MimeType == "" && m.MediaMime != "" {
			metaCopy.MimeType = m.MediaMime
		}
		if metaCopy.Filename == "" && m.MediaFilename != "" {
			metaCopy.Filename = m.MediaFilename
		}
		if b, err := json.Marshal(metaCopy); err == nil {
			mediaJSON = string(b)
		}
		if m.MediaMime == "" && metaCopy.MimeType != "" {
			m.MediaMime = metaCopy.MimeType
		}
		if m.MediaFilename == "" && metaCopy.Filename != "" {
			m.MediaFilename = metaCopy.Filename
		}
	}
	if revoked == 1 {
		mediaJSON = ""
	}

	_, err := d.sql.Exec(`
		INSERT INTO messages (
			chat_jid, id, sender_jid, raw_sender_jid, sender_name, from_me, ts, msg_type, body,
			quoted_id, quoted_body, media_mime, media_filename,
			media_json, media_path, transcript, edited, revoked
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(chat_jid, id) DO UPDATE SET
			raw_sender_jid = CASE WHEN excluded.raw_sender_jid != '' THEN excluded.raw_sender_jid ELSE messages.raw_sender_jid END,
			sender_name = CASE WHEN excluded.sender_name != '' THEN excluded.sender_name ELSE messages.sender_name END,
			body = CASE
				WHEN messages.revoked = 1 THEN messages.body
				WHEN messages.edited = 1 AND excluded.edited = 0 THEN messages.body
				WHEN excluded.body != '' THEN excluded.body
				ELSE messages.body
			END,
			msg_type = CASE WHEN excluded.msg_type != '' THEN excluded.msg_type ELSE messages.msg_type END,
			quoted_id = CASE WHEN excluded.quoted_id != '' THEN excluded.quoted_id ELSE messages.quoted_id END,
			quoted_body = CASE WHEN excluded.quoted_body != '' THEN excluded.quoted_body ELSE messages.quoted_body END,
			media_mime = CASE WHEN excluded.media_mime != '' THEN excluded.media_mime ELSE messages.media_mime END,
			media_filename = CASE WHEN excluded.media_filename != '' THEN excluded.media_filename ELSE messages.media_filename END,
			media_json = CASE
				WHEN messages.revoked = 1 OR excluded.revoked = 1 THEN ''
				WHEN excluded.media_json != '' THEN excluded.media_json
				ELSE messages.media_json
			END,
			media_path = CASE WHEN excluded.media_path != '' THEN excluded.media_path ELSE messages.media_path END,
			transcript = CASE WHEN excluded.transcript != '' THEN excluded.transcript ELSE messages.transcript END,
			edited = CASE WHEN excluded.edited = 1 THEN 1 ELSE messages.edited END,
			revoked = CASE WHEN excluded.revoked = 1 THEN 1 ELSE messages.revoked END
	`, m.ChatJID, m.ID, m.SenderJID, m.RawSenderJID, m.SenderName, fromMe, m.Timestamp, m.MsgType, m.Body,
		m.QuotedID, m.QuotedBody, m.MediaMime, m.MediaFilename,
		mediaJSON, m.MediaPath, m.Transcript, edited, revoked)
	if err != nil {
		return err
	}

	return d.UpsertChat(Chat{
		JID:        m.ChatJID,
		LIDJID:     chatLID,
		Phone:      PhoneFromJID(m.ChatJID),
		Name:       chatName,
		PushName:   pushName,
		IsGroup:    isGroup,
		LastTS:     m.Timestamp,
		LastText:   m.Body,
		LastFromMe: m.FromMe,
	})
}

func (d *DB) UpdateMessageBody(chatJID, msgID, newBody string) error {
	if chatJID == "" || msgID == "" {
		return nil
	}
	_, err := d.sql.Exec(`UPDATE messages SET body = ? WHERE chat_jid = ? AND id = ?`, newBody, chatJID, msgID)
	return err
}

func (d *DB) SetMessageMediaPath(chatJID, msgID, path string) error {
	if chatJID == "" || msgID == "" {
		return nil
	}
	_, err := d.sql.Exec(`UPDATE messages SET media_path = ? WHERE chat_jid = ? AND id = ?`, path, chatJID, msgID)
	return err
}

func (d *DB) SetMessageTranscript(chatJID, msgID, transcript string) error {
	if chatJID == "" || msgID == "" {
		return nil
	}
	_, err := d.sql.Exec(`UPDATE messages SET transcript = ? WHERE chat_jid = ? AND id = ?`, transcript, chatJID, msgID)
	return err
}

func (d *DB) MarkMessageEdited(chatJID, msgID, newBody string) error {
	if chatJID == "" || msgID == "" {
		return nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`UPDATE messages SET body = ?, edited = 1 WHERE chat_jid = ? AND id = ?`, newBody, chatJID, msgID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		var latestID string
		err = tx.QueryRow(`SELECT id FROM messages WHERE chat_jid = ? ORDER BY ts DESC, rowid DESC LIMIT 1`, chatJID).Scan(&latestID)
		if err == nil && latestID == msgID {
			if _, err = tx.Exec(`UPDATE chats SET last_text = ?, updated_at = ? WHERE jid = ?`, newBody, time.Now().Unix(), chatJID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (d *DB) MarkMessageRevoked(chatJID, msgID string) error {
	if chatJID == "" || msgID == "" {
		return nil
	}
	const revokedBody = "[mensagem apagada]"
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.Exec(`UPDATE messages SET body = ?, revoked = 1, media_json = '' WHERE chat_jid = ? AND id = ?`, revokedBody, chatJID, msgID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		var latestID string
		err = tx.QueryRow(`SELECT id FROM messages WHERE chat_jid = ? ORDER BY ts DESC, rowid DESC LIMIT 1`, chatJID).Scan(&latestID)
		if err == nil && latestID == msgID {
			if _, err = tx.Exec(`UPDATE chats SET last_text = ?, updated_at = ? WHERE jid = ?`, revokedBody, time.Now().Unix(), chatJID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (d *DB) UpsertReaction(chatJID, targetMsgID, senderJID, senderName, emoji string, ts int64) error {
	if chatJID == "" || targetMsgID == "" || senderJID == "" {
		return nil
	}
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		_, err := d.sql.Exec(`DELETE FROM reactions WHERE chat_jid = ? AND target_msg_id = ? AND sender_jid = ?`, chatJID, targetMsgID, senderJID)
		return err
	}
	if ts == 0 {
		ts = time.Now().Unix()
	}
	_, err := d.sql.Exec(`
		INSERT INTO reactions (chat_jid, target_msg_id, sender_jid, sender_name, emoji, ts)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(chat_jid, target_msg_id, sender_jid) DO UPDATE SET
			sender_name = CASE WHEN excluded.sender_name != '' THEN excluded.sender_name ELSE reactions.sender_name END,
			emoji = excluded.emoji,
			ts = CASE WHEN excluded.ts > 0 THEN excluded.ts ELSE reactions.ts END
	`, chatJID, targetMsgID, senderJID, senderName, emoji, ts)
	return err
}

func (d *DB) GetReactions(chatJID, targetMsgID string) ([]Reaction, error) {
	if chatJID == "" || targetMsgID == "" {
		return nil, nil
	}
	rows, err := d.sql.Query(`
		SELECT chat_jid, target_msg_id, sender_jid, sender_name, emoji, ts
		FROM reactions
		WHERE chat_jid = ? AND target_msg_id = ?
		ORDER BY ts ASC, sender_jid ASC
	`, chatJID, targetMsgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Reaction
	for rows.Next() {
		var r Reaction
		if err := rows.Scan(&r.ChatJID, &r.TargetMsgID, &r.SenderJID, &r.SenderName, &r.Emoji, &r.Timestamp); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	for i := range out {
		if out[i].SenderName == "" && out[i].SenderJID != "" {
			out[i].SenderName = d.LookupDisplayName(out[i].SenderJID)
		}
	}
	return out, nil
}

func (d *DB) attachReactions(msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	type msgKey struct {
		chatJID string
		msgID   string
	}
	byChat := map[string][]string{}
	seenID := map[msgKey]bool{}
	for _, m := range msgs {
		k := msgKey{chatJID: m.ChatJID, msgID: m.ID}
		if !seenID[k] {
			seenID[k] = true
			byChat[m.ChatJID] = append(byChat[m.ChatJID], m.ID)
		}
	}

	reactionsByKey := map[msgKey][]Reaction{}
	for chatJID, ids := range byChat {
		for start := 0; start < len(ids); start += 200 {
			end := start + 200
			if end > len(ids) {
				end = len(ids)
			}
			chunk := ids[start:end]
			placeholders := make([]string, len(chunk))
			args := make([]any, 0, len(chunk)+1)
			args = append(args, chatJID)
			for i, id := range chunk {
				placeholders[i] = "?"
				args = append(args, id)
			}
			q := fmt.Sprintf(`
				SELECT chat_jid, target_msg_id, sender_jid, sender_name, emoji, ts
				FROM reactions
				WHERE chat_jid = ? AND target_msg_id IN (%s)
				ORDER BY ts ASC, sender_jid ASC
			`, strings.Join(placeholders, ","))
			rows, err := d.sql.Query(q, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var r Reaction
				if err := rows.Scan(&r.ChatJID, &r.TargetMsgID, &r.SenderJID, &r.SenderName, &r.Emoji, &r.Timestamp); err != nil {
					_ = rows.Close()
					return err
				}
				k := msgKey{chatJID: r.ChatJID, msgID: r.TargetMsgID}
				reactionsByKey[k] = append(reactionsByKey[k], r)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			_ = rows.Close()
		}
	}

	nameCache := map[string]string{}
	for i := range msgs {
		k := msgKey{chatJID: msgs[i].ChatJID, msgID: msgs[i].ID}
		reacs := reactionsByKey[k]
		if len(reacs) == 0 {
			continue
		}
		for j := range reacs {
			if reacs[j].SenderName == "" && reacs[j].SenderJID != "" {
				name, ok := nameCache[reacs[j].SenderJID]
				if !ok {
					name = d.LookupDisplayName(reacs[j].SenderJID)
					nameCache[reacs[j].SenderJID] = name
				}
				reacs[j].SenderName = name
			}
		}
		msgs[i].Reactions = reacs
	}
	return nil
}

func (d *DB) ClearChatUnread(chatJID string) error {
	return d.SetChatUnread(chatJID, 0)
}

func (d *DB) SetChatUnread(chatJID string, count int) error {
	if chatJID == "" {
		return nil
	}
	if count < 0 {
		count = 0
	}
	_, err := d.sql.Exec(`UPDATE chats SET unread_count = ?, updated_at = ? WHERE jid = ?`, count, time.Now().Unix(), chatJID)
	return err
}

func (d *DB) GetOldestMessage(chatJID string) (*Message, error) {
	chatJID = strings.TrimSpace(chatJID)
	if chatJID == "" {
		return nil, ErrMessageNotFound
	}
	var m Message
	var fromMe, edited, revoked int
	err := d.sql.QueryRow(`
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE chat_jid = ? AND ts > 0
		ORDER BY ts ASC, rowid ASC
		LIMIT 1
	`, chatJID).Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...)
	if errors.Is(err, sql.ErrNoRows) {
		err = d.sql.QueryRow(`
			SELECT `+messageSelectCols+`
			FROM messages
			WHERE chat_jid = ?
			ORDER BY ts ASC, rowid ASC
			LIMIT 1
		`, chatJID).Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMessageNotFound
	}
	if err != nil {
		return nil, err
	}
	hydrateMessage(&m, fromMe, edited, revoked)
	m.ChatName = d.LookupDisplayName(m.ChatJID)
	if m.SenderName == "" && !m.FromMe {
		m.SenderName = d.LookupDisplayName(m.SenderJID)
	}
	msgs := []Message{m}
	if err := d.attachReactions(msgs); err != nil {
		return nil, err
	}
	return &msgs[0], nil
}

func (d *DB) GetMessageByID(chatJID, msgID string) (*Message, error) {
	chatJID = strings.TrimSpace(chatJID)
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil, ErrMessageNotFound
	}
	if chatJID == "" {
		return d.GetMessageByIDGlobal(msgID)
	}
	var m Message
	var fromMe, edited, revoked int
	err := d.sql.QueryRow(`
		SELECT `+messageSelectCols+`
		FROM messages WHERE chat_jid = ? AND id = ?
	`, chatJID, msgID).Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMessageNotFound
	}
	if err != nil {
		return nil, err
	}
	hydrateMessage(&m, fromMe, edited, revoked)
	m.ChatName = d.LookupDisplayName(m.ChatJID)
	if m.SenderName == "" && !m.FromMe {
		m.SenderName = d.LookupDisplayName(m.SenderJID)
	}
	msgs := []Message{m}
	if err := d.attachReactions(msgs); err != nil {
		return nil, err
	}
	return &msgs[0], nil
}

func (d *DB) GetMessageByIDGlobal(msgID string) (*Message, error) {
	msgID = strings.TrimSpace(msgID)
	if msgID == "" {
		return nil, ErrMessageNotFound
	}
	rows, err := d.sql.Query(`
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE id = ?
		ORDER BY ts DESC, rowid DESC
	`, msgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var matches []Message
	for rows.Next() {
		var m Message
		var fromMe, edited, revoked int
		if err := rows.Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...); err != nil {
			return nil, err
		}
		hydrateMessage(&m, fromMe, edited, revoked)
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	if len(matches) == 0 {
		return nil, ErrMessageNotFound
	}
	if len(matches) > 1 {
		cands := make([]Candidate, 0, len(matches))
		for _, m := range matches {
			cands = append(cands, Candidate{
				JID:     m.ChatJID,
				Phone:   PhoneFromJID(m.ChatJID),
				Name:    d.LookupDisplayName(m.ChatJID),
				IsGroup: strings.HasSuffix(m.ChatJID, "@g.us"),
				LastTS:  m.Timestamp,
				Source:  "message",
			})
		}
		return nil, &AmbiguousError{Query: msgID, Candidates: cands}
	}

	matches[0].ChatName = d.LookupDisplayName(matches[0].ChatJID)
	if matches[0].SenderName == "" && !matches[0].FromMe {
		matches[0].SenderName = d.LookupDisplayName(matches[0].SenderJID)
	}
	if err := d.attachReactions(matches); err != nil {
		return nil, err
	}
	return &matches[0], nil
}

func (d *DB) LookupDisplayName(jid string) string {
	if jid == "" {
		return ""
	}
	var full, first, push, biz string
	err := d.sql.QueryRow(`
		SELECT full_name, first_name, push_name, business_name
		FROM contacts WHERE jid = ? OR (lid_jid != '' AND lid_jid = ?) LIMIT 1
	`, jid, jid).Scan(&full, &first, &push, &biz)
	if err == nil {
		if n := firstNonEmpty(full, biz, push, first); n != "" {
			return n
		}
	}
	var name, cpush string
	err = d.sql.QueryRow(`
		SELECT name, push_name FROM chats WHERE jid = ? OR (lid_jid != '' AND lid_jid = ?) LIMIT 1
	`, jid, jid).Scan(&name, &cpush)
	if err == nil {
		if n := firstNonEmpty(name, cpush); n != "" {
			return n
		}
	}
	return PhoneFromJID(jid)
}

func (d *DB) ListChats(limit int, query string, onlyGroups bool, onlyUnread bool) ([]Chat, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 500 {
		limit = 500
	}
	return d.listChatsLimit(limit, query, onlyGroups, onlyUnread)
}

func (d *DB) listChatsLimit(limit int, query string, onlyGroups bool, onlyUnread bool) ([]Chat, error) {
	rows, err := d.sql.Query(`
		SELECT
			c.jid, c.lid_jid, c.phone,
			COALESCE(NULLIF(ct.full_name,''), NULLIF(c.name,''), NULLIF(ct.business_name,''), NULLIF(ct.push_name,''), NULLIF(c.push_name,''), NULLIF(c.phone,''), c.jid) AS display_name,
			COALESCE(NULLIF(ct.push_name,''), c.push_name) AS push_name,
			c.is_group, c.last_ts, c.last_text, c.last_from_me, c.unread_count
		FROM chats c
		LEFT JOIN contacts ct ON ct.jid = c.jid OR (ct.lid_jid != '' AND ct.lid_jid = c.jid)
		WHERE c.jid NOT LIKE '%@broadcast' AND c.jid NOT LIKE '%@newsletter'
		ORDER BY c.last_ts DESC, display_name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	normQ := FoldText(query)
	digitsQ := DigitsOnly(query)
	var out []Chat
	for rows.Next() {
		var c Chat
		var isGroup, fromMe int
		if err := rows.Scan(&c.JID, &c.LIDJID, &c.Phone, &c.Name, &c.PushName, &isGroup, &c.LastTS, &c.LastText, &fromMe, &c.UnreadCount); err != nil {
			return nil, err
		}
		c.IsGroup = isGroup == 1
		c.LastFromMe = fromMe == 1
		if onlyGroups && !c.IsGroup {
			continue
		}
		if onlyUnread && c.UnreadCount == 0 {
			continue
		}
		if normQ != "" {
			match := strings.Contains(FoldText(c.Name), normQ) ||
				strings.Contains(FoldText(c.PushName), normQ) ||
				strings.Contains(FoldText(c.JID), normQ) ||
				strings.Contains(FoldText(c.LastText), normQ)
			if !match && len(digitsQ) >= 4 {
				match = PhoneMatches(c.Phone, digitsQ)
			}
			if !match {
				continue
			}
		}
		out = append(out, c)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

func (d *DB) ListContacts(query string, limit int) ([]Contact, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	return d.listContactsLimit(query, limit)
}

func (d *DB) listContactsLimit(query string, limit int) ([]Contact, error) {
	rows, err := d.sql.Query(`
		SELECT jid, lid_jid, phone, full_name, first_name, push_name, business_name
		FROM contacts
		ORDER BY COALESCE(NULLIF(full_name,''), NULLIF(business_name,''), NULLIF(push_name,''), jid) ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	normQ := FoldText(query)
	digitsQ := DigitsOnly(query)
	var out []Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.JID, &c.LIDJID, &c.Phone, &c.FullName, &c.FirstName, &c.PushName, &c.BusinessName); err != nil {
			return nil, err
		}
		if normQ != "" {
			match := strings.Contains(FoldText(c.FullName), normQ) ||
				strings.Contains(FoldText(c.FirstName), normQ) ||
				strings.Contains(FoldText(c.PushName), normQ) ||
				strings.Contains(FoldText(c.BusinessName), normQ) ||
				strings.Contains(FoldText(c.JID), normQ)
			if !match && len(digitsQ) >= 4 {
				match = PhoneMatches(c.Phone, digitsQ)
			}
			if !match {
				continue
			}
		}
		out = append(out, c)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, rows.Err()
}

func (d *DB) GetMessages(chatJID string, limit int, sinceTS int64) ([]Message, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := d.sql.Query(`
		SELECT `+messageSelectCols+`
		FROM messages
		WHERE chat_jid = ? AND ts >= ?
		ORDER BY ts DESC, rowid DESC
		LIMIT ?
	`, chatJID, sinceTS, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var msgs []Message
	for rows.Next() {
		var m Message
		var fromMe, edited, revoked int
		if err := rows.Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...); err != nil {
			return nil, err
		}
		hydrateMessage(&m, fromMe, edited, revoked)
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	for i := range msgs {
		if msgs[i].SenderName == "" && !msgs[i].FromMe {
			msgs[i].SenderName = d.LookupDisplayName(msgs[i].SenderJID)
		}
	}
	if err := d.attachReactions(msgs); err != nil {
		return nil, err
	}
	// Reverse to chronological order (oldest -> newest)
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, nil
}

func (d *DB) SearchMessages(query string, chatJID string, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 300 {
		limit = 300
	}
	normQ := FoldText(query)
	if normQ == "" {
		return nil, nil
	}

	var rows *sql.Rows
	var err error
	if chatJID != "" {
		rows, err = d.sql.Query(`
			SELECT `+messageSelectCols+`
			FROM messages WHERE chat_jid = ? ORDER BY ts DESC, rowid DESC LIMIT 5000
		`, chatJID)
	} else {
		rows, err = d.sql.Query(`
			SELECT `+messageSelectCols+`
			FROM messages ORDER BY ts DESC, rowid DESC LIMIT 10000
		`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var m Message
		var fromMe, edited, revoked int
		if err := rows.Scan(scanMessageFields(&m, &fromMe, &edited, &revoked)...); err != nil {
			return nil, err
		}
		hydrateMessage(&m, fromMe, edited, revoked)
		if !strings.Contains(FoldText(m.Body), normQ) &&
			!strings.Contains(FoldText(m.MediaFilename), normQ) &&
			!strings.Contains(FoldText(m.Transcript), normQ) {
			continue
		}
		out = append(out, m)
		if len(out) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	chatNames := map[string]string{}
	for i := range out {
		cn, ok := chatNames[out[i].ChatJID]
		if !ok {
			cn = d.LookupDisplayName(out[i].ChatJID)
			chatNames[out[i].ChatJID] = cn
		}
		out[i].ChatName = cn
		if out[i].SenderName == "" && !out[i].FromMe {
			out[i].SenderName = d.LookupDisplayName(out[i].SenderJID)
		}
	}
	if err := d.attachReactions(out); err != nil {
		return nil, err
	}
	return out, nil
}

// ResolveContact finds a unique chat/contact matching query (JID, phone number, or accent-insensitive name).
// If strict is true (used for sending), multiple partial matches return *AmbiguousError instead of guessing.
func (d *DB) ResolveContact(query string, strict bool) (Candidate, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Candidate{}, ErrNotFound
	}

	// 1. Exact JID match
	if strings.Contains(q, "@") {
		var c Candidate
		var isGroup int
		err := d.sql.QueryRow(`
			SELECT jid, phone, COALESCE(NULLIF(name,''), NULLIF(push_name,''), phone, jid), is_group, last_ts
			FROM chats WHERE jid = ? OR lid_jid = ? LIMIT 1
		`, q, q).Scan(&c.JID, &c.Phone, &c.Name, &isGroup, &c.LastTS)
		if err == nil {
			c.IsGroup = isGroup == 1
			c.Source = "chat"
			return c, nil
		}
		err = d.sql.QueryRow(`
			SELECT jid, phone, COALESCE(NULLIF(full_name,''), NULLIF(business_name,''), NULLIF(push_name,''), phone, jid)
			FROM contacts WHERE jid = ? OR lid_jid = ? LIMIT 1
		`, q, q).Scan(&c.JID, &c.Phone, &c.Name)
		if err == nil {
			c.Source = "contact"
			return c, nil
		}
		return Candidate{JID: q, Phone: PhoneFromJID(q), Name: q, IsGroup: strings.HasSuffix(q, "@g.us"), Source: "jid"}, nil
	}

	// Collect all known chats + contacts into unified candidate map keyed by JID
	byJID := map[string]Candidate{}
	chats, err := d.listChatsLimit(0, "", false, false)
	if err != nil {
		return Candidate{}, err
	}
	for _, ch := range chats {
		byJID[ch.JID] = Candidate{
			JID:     ch.JID,
			Phone:   ch.Phone,
			Name:    ch.Name,
			IsGroup: ch.IsGroup,
			LastTS:  ch.LastTS,
			Source:  "chat",
		}
	}
	contacts, err := d.listContactsLimit("", 0)
	if err != nil {
		return Candidate{}, err
	}
	for _, ct := range contacts {
		if existing, ok := byJID[ct.JID]; ok {
			if best := BestContactName(ct); best != "" {
				existing.Name = best
			}
			if existing.Phone == "" {
				existing.Phone = ct.Phone
			}
			byJID[ct.JID] = existing
			continue
		}
		byJID[ct.JID] = Candidate{
			JID:    ct.JID,
			Phone:  ct.Phone,
			Name:   firstNonEmpty(BestContactName(ct), ct.Phone, ct.JID),
			Source: "contact",
		}
	}

	digitsQ := DigitsOnly(q)
	isPurePhone := len(digitsQ) >= 8 && strings.Trim(q, "0123456789+-() .") == ""
	normQ := FoldText(q)

	var exactMatches []Candidate
	var partialMatches []Candidate

	for _, c := range byJID {
		if isPurePhone && c.Phone != "" && !c.IsGroup {
			if PhoneMatchesExact(c.Phone, digitsQ) {
				exactMatches = append(exactMatches, c)
				continue
			}
		}
		normName := FoldText(c.Name)
		if normName != "" && normName == normQ {
			exactMatches = append(exactMatches, c)
			continue
		}
		if normQ != "" && (strings.Contains(normName, normQ) || (len(digitsQ) >= 4 && c.Phone != "" && PhoneMatches(c.Phone, digitsQ))) {
			partialMatches = append(partialMatches, c)
		}
	}

	sortCandidates := func(list []Candidate) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].LastTS != list[j].LastTS {
				return list[i].LastTS > list[j].LastTS
			}
			return list[i].Name < list[j].Name
		})
	}
	sortCandidates(exactMatches)
	sortCandidates(partialMatches)

	if len(exactMatches) == 1 {
		return exactMatches[0], nil
	}
	if len(exactMatches) > 1 {
		if !strict {
			return exactMatches[0], nil
		}
		return Candidate{}, &AmbiguousError{Query: q, Candidates: exactMatches}
	}
	if len(partialMatches) == 1 {
		return partialMatches[0], nil
	}
	if len(partialMatches) > 1 {
		if !strict {
			return partialMatches[0], nil
		}
		return Candidate{}, &AmbiguousError{Query: q, Candidates: partialMatches}
	}
	return Candidate{}, ErrNotFound
}

func BestContactName(c Contact) string {
	return firstNonEmpty(c.FullName, c.BusinessName, c.PushName, c.FirstName)
}

func PhoneFromJID(jid string) string {
	if !strings.HasSuffix(jid, "@s.whatsapp.net") {
		return ""
	}
	user := strings.SplitN(jid, "@", 2)[0]
	user = strings.SplitN(user, ":", 2)[0]
	return DigitsOnly(user)
}

func DigitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeBRPhoneCandidates returns canonical international variants for a phone string,
// handling Brazilian country code 55 and the 9th-digit quirk (55DD9XXXXXXXX <-> 55DDXXXXXXXX).
func NormalizeBRPhoneCandidates(raw string) []string {
	d := DigitsOnly(raw)
	if len(d) < 8 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(d)
	// Strip leading 0 if user typed 0119...
	if strings.HasPrefix(d, "0") && len(d) >= 11 {
		d = d[1:]
		add(d)
	}
	// If 10 or 11 digits, assume Brazil (+55)
	if len(d) == 10 || len(d) == 11 {
		br := "55" + d
		add(br)
		d = br
	}
	// Brazilian 9th-digit toggle: 55 + 2-digit DDD + 9 + 8 digits (len 13) <-> 55 + 2-digit DDD + 8 digits (len 12)
	if strings.HasPrefix(d, "55") {
		if len(d) == 13 && d[4] == '9' {
			add(d[:4] + d[5:])
		} else if len(d) == 12 {
			add(d[:4] + "9" + d[4:])
		}
	}
	return out
}

func PhoneMatchesExact(storedPhone, queryDigits string) bool {
	if storedPhone == "" || queryDigits == "" {
		return false
	}
	storedSet := map[string]bool{}
	for _, v := range NormalizeBRPhoneCandidates(storedPhone) {
		storedSet[v] = true
	}
	for _, v := range NormalizeBRPhoneCandidates(queryDigits) {
		if storedSet[v] {
			return true
		}
	}
	return false
}

func PhoneMatches(storedPhone, queryDigits string) bool {
	if PhoneMatchesExact(storedPhone, queryDigits) {
		return true
	}
	return strings.Contains(DigitsOnly(storedPhone), DigitsOnly(queryDigits))
}

func FoldText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	res, _, err := transform.String(t, s)
	if err != nil {
		return strings.ToLower(s)
	}
	return strings.ToLower(res)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
