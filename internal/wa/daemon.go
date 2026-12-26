package wa

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	localmedia "github.com/thiagofc7/wpp-headless/internal/media"
	localstore "github.com/thiagofc7/wpp-headless/internal/store"
)

type Status struct {
	Connected       bool   `json:"connected"`
	LoggedIn        bool   `json:"logged_in"`
	Paired          bool   `json:"paired"`
	State           string `json:"state"`
	JID             string `json:"jid,omitempty"`
	Phone           string `json:"phone,omitempty"`
	PushName        string `json:"push_name,omitempty"`
	StartedAt       int64  `json:"started_at"`
	UptimeSec       int64  `json:"uptime_sec"`
	LastEvent       string `json:"last_event,omitempty"`
	LastEventAt     int64  `json:"last_event_at,omitempty"`
	LastSyncAt      int64  `json:"last_sync_at,omitempty"`
	ChatsCount      int    `json:"chats_count"`
	MessagesCount   int    `json:"messages_count"`
	ContactsCount   int    `json:"contacts_count"`
	PairState       string `json:"pair_state,omitempty"`
	HasActiveQR     bool   `json:"has_active_qr"`
	QRExpiresAtUnix int64  `json:"qr_expires_at,omitempty"`
}

type QRState struct {
	Paired      bool   `json:"paired"`
	Connected   bool   `json:"connected"`
	PairState   string `json:"pair_state"`
	Code        string `json:"code,omitempty"`
	ExpiresAt   int64  `json:"expires_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
	PhoneNumber string `json:"phone,omitempty"`
}

type SendResult struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
	ChatName  string `json:"chat_name"`
	Timestamp int64  `json:"ts"`
}

type Daemon struct {
	dataDir   string
	waSQLDB   *sql.DB
	container *sqlstore.Container
	device    *store.Device
	cli       *whatsmeow.Client
	db        *localstore.DB
	startedAt time.Time

	mu          sync.RWMutex
	connected   bool
	loggedIn    bool
	state       string
	lastEvent   string
	lastEventAt int64
	lastSyncAt  int64

	pairMu      sync.Mutex
	pairCancel  context.CancelFunc
	pairState   string
	qrCode      string
	qrExpiresAt time.Time
	qrUpdatedAt time.Time
	pairErr     string

	stopCh chan struct{}
	once   sync.Once
}

func NewDaemon(ctx context.Context, dataDir string) (*Daemon, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("criar diretório de dados: %w", err)
	}

	// Identifica o aparelho como cliente Linux padrão
	store.DeviceProps.Os = proto.String("Linux")
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
	store.DeviceProps.RequireFullSync = proto.Bool(false)

	waDBPath := filepath.Join(dataDir, "whatsmeow.db")
	waDSN := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", waDBPath)
	rawDB, err := sql.Open("sqlite", waDSN)
	if err != nil {
		return nil, fmt.Errorf("abrir whatsmeow.db: %w", err)
	}
	rawDB.SetMaxOpenConns(1)
	_ = os.Chmod(waDBPath, 0o600)

	waLogger := waLog.Stdout("WA", "WARN", false)
	container := sqlstore.NewWithDB(rawDB, "sqlite3", waLogger)
	if err := container.Upgrade(ctx); err != nil {
		_ = rawDB.Close()
		return nil, fmt.Errorf("upgrade sqlstore: %w", err)
	}

	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = rawDB.Close()
		return nil, fmt.Errorf("carregar device: %w", err)
	}

	msgDBPath := filepath.Join(dataDir, "mensagens.db")
	msgDB, err := localstore.Open(msgDBPath)
	if err != nil {
		_ = rawDB.Close()
		return nil, fmt.Errorf("abrir mensagens.db: %w", err)
	}

	cli := whatsmeow.NewClient(device, waLog.Stdout("Client", "WARN", false))
	cli.EnableAutoReconnect = true
	cli.AutoTrustIdentity = true

	d := &Daemon{
		dataDir:   dataDir,
		waSQLDB:   rawDB,
		container: container,
		device:    device,
		cli:       cli,
		db:        msgDB,
		startedAt: time.Now(),
		state:     "starting",
		pairState: "idle",
		stopCh:    make(chan struct{}),
	}

	cli.AddEventHandler(d.onEvent)
	return d, nil
}

func (d *Daemon) Start(ctx context.Context) error {
	if d.cli.Store.ID != nil {
		d.setState("connecting", "startup_connect")
		if err := d.cli.Connect(); err != nil {
			d.setState("disconnected", "connect_error: "+err.Error())
			log.Printf("[wppd] erro ao conectar na inicialização (watchdog tentará reconectar): %v", err)
		}
	} else {
		d.setState("unpaired", "awaiting_pair")
		if err := d.StartPairing(); err != nil {
			log.Printf("[wppd] erro ao iniciar pareamento inicial: %v", err)
		}
	}

	go d.reconnectWatchdog()
	go d.mediaPruneLoop()
	return nil
}

func (d *Daemon) Close() {
	d.once.Do(func() {
		close(d.stopCh)
		d.pairMu.Lock()
		if d.pairCancel != nil {
			d.pairCancel()
			d.pairCancel = nil
		}
		d.pairMu.Unlock()

		if d.cli != nil {
			d.cli.Disconnect()
		}
		if d.db != nil {
			_ = d.db.Close()
		}
		if d.waSQLDB != nil {
			_, _ = d.waSQLDB.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`)
			_ = d.waSQLDB.Close()
		}
	})
}

func (d *Daemon) DB() *localstore.DB {
	return d.db
}

func (d *Daemon) DataDir() string {
	return d.dataDir
}

func (d *Daemon) PruneMediaCache() (int, int64, error) {
	dir := localmedia.MediaCacheDir(d.dataDir)
	return localmedia.PruneOld(dir, localmedia.DefaultMaxAge, localmedia.DefaultMaxBytes)
}

func (d *Daemon) mediaPruneLoop() {
	if removed, freed, err := d.PruneMediaCache(); err == nil && removed > 0 {
		log.Printf("[wppd] limpeza de cache de mídia: %d arquivo(s) removidos (%d bytes liberados)", removed, freed)
	}
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if removed, freed, err := d.PruneMediaCache(); err == nil && removed > 0 {
				log.Printf("[wppd] limpeza periódica de cache de mídia: %d arquivo(s) removidos (%d bytes liberados)", removed, freed)
			}
		}
	}
}

func (d *Daemon) requireLoggedIn() error {
	if d.cli == nil || !d.cli.IsLoggedIn() {
		return errors.New("WhatsApp não está conectado")
	}
	return nil
}

func (d *Daemon) myJID() types.JID {
	if d.cli != nil && d.cli.Store != nil && d.cli.Store.ID != nil {
		return d.cli.Store.ID.ToNonAD()
	}
	return types.EmptyJID
}

func (d *Daemon) myJIDString() string {
	j := d.myJID()
	if j.IsEmpty() {
		return ""
	}
	return j.String()
}

func (d *Daemon) buildReplyContextInfo(chatJID, replyToID string) (*waE2E.ContextInfo, string) {
	replyToID = strings.TrimSpace(replyToID)
	if replyToID == "" {
		return nil, ""
	}
	participant := chatJID
	var quotedBody string
	if prev, err := d.db.GetMessageByID(chatJID, replyToID); err == nil && prev != nil {
		quotedBody = prev.Body
		switch {
		case prev.RawSenderJID != "":
			participant = prev.RawSenderJID
		case prev.SenderJID != "":
			participant = prev.SenderJID
		case prev.FromMe && d.myJIDString() != "":
			participant = d.myJIDString()
		}
	}
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(replyToID),
		Participant:   proto.String(participant),
		QuotedMessage: &waE2E.Message{Conversation: proto.String(quotedBody)},
	}, quotedBody
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return proto.String(s)
}

func (d *Daemon) Status() Status {
	d.mu.RLock()
	st := Status{
		Connected:   d.connected && d.cli.IsConnected(),
		LoggedIn:    d.loggedIn && d.cli.IsLoggedIn(),
		Paired:      d.cli.Store.ID != nil,
		State:       d.state,
		StartedAt:   d.startedAt.Unix(),
		UptimeSec:   int64(time.Since(d.startedAt).Seconds()),
		LastEvent:   d.lastEvent,
		LastEventAt: d.lastEventAt,
		LastSyncAt:  d.lastSyncAt,
	}
	d.mu.RUnlock()

	if d.cli.Store.ID != nil {
		st.JID = d.cli.Store.ID.ToNonAD().String()
		st.Phone = d.cli.Store.ID.User
		st.PushName = d.cli.Store.PushName
	}

	d.pairMu.Lock()
	st.PairState = d.pairState
	if d.qrCode != "" && time.Now().Before(d.qrExpiresAt) {
		st.HasActiveQR = true
		st.QRExpiresAtUnix = d.qrExpiresAt.Unix()
	}
	d.pairMu.Unlock()

	chats, msgs, contacts, err := d.db.Stats()
	if err == nil {
		st.ChatsCount = chats
		st.MessagesCount = msgs
		st.ContactsCount = contacts
	}
	return st
}

func (d *Daemon) QRState() QRState {
	paired := d.cli.Store.ID != nil
	phone := ""
	if paired {
		phone = d.cli.Store.ID.User
	}
	d.pairMu.Lock()
	defer d.pairMu.Unlock()

	code := d.qrCode
	exp := int64(0)
	if !d.qrExpiresAt.IsZero() {
		exp = d.qrExpiresAt.Unix()
		if time.Now().After(d.qrExpiresAt) {
			code = ""
		}
	}
	upd := int64(0)
	if !d.qrUpdatedAt.IsZero() {
		upd = d.qrUpdatedAt.Unix()
	}
	return QRState{
		Paired:      paired,
		Connected:   d.cli.IsConnected(),
		PairState:   d.pairState,
		Code:        code,
		ExpiresAt:   exp,
		LastError:   d.pairErr,
		UpdatedAt:   upd,
		PhoneNumber: phone,
	}
}

func (d *Daemon) StartPairing() error {
	if d.cli.Store.ID != nil {
		return nil
	}

	d.pairMu.Lock()
	if d.pairState == "qr_ready" && d.qrCode != "" && time.Now().Before(d.qrExpiresAt.Add(-5*time.Second)) {
		d.pairMu.Unlock()
		return nil
	}
	if d.pairState == "starting" {
		d.pairMu.Unlock()
		return nil
	}
	if d.pairCancel != nil {
		d.pairCancel()
	}
	if d.cli.IsConnected() {
		d.cli.Disconnect()
	}

	pairCtx, cancel := context.WithCancel(context.Background())
	d.pairCancel = cancel
	d.pairState = "starting"
	d.qrCode = ""
	d.qrExpiresAt = time.Time{}
	d.pairErr = ""
	d.pairMu.Unlock()

	qrChan, err := d.cli.GetQRChannel(pairCtx)
	if err != nil {
		d.pairMu.Lock()
		d.pairState = "error"
		d.pairErr = err.Error()
		d.pairMu.Unlock()
		cancel()
		return err
	}

	if err := d.cli.Connect(); err != nil {
		d.pairMu.Lock()
		d.pairState = "error"
		d.pairErr = err.Error()
		d.pairMu.Unlock()
		cancel()
		return err
	}

	go func() {
		defer cancel()
		for evt := range qrChan {
			d.pairMu.Lock()
			switch evt.Event {
			case "code":
				d.qrCode = evt.Code
				ttl := evt.Timeout
				if ttl <= 0 {
					ttl = 40 * time.Second
				}
				d.qrExpiresAt = time.Now().Add(ttl)
				d.qrUpdatedAt = time.Now()
				d.pairState = "qr_ready"
				d.pairErr = ""
				log.Printf("[wppd] novo QR gerado (expira em %s)", ttl.Round(time.Second))
			case "success":
				d.qrCode = ""
				d.qrExpiresAt = time.Time{}
				d.pairState = "paired"
				d.pairErr = ""
				log.Printf("[wppd] pareamento concluído com sucesso!")
			case "timeout":
				d.qrCode = ""
				d.qrExpiresAt = time.Time{}
				d.pairState = "timeout"
				d.pairErr = "QR expirou sem leitura; rode 'wpp qr' para gerar um novo"
				log.Printf("[wppd] tempo de QR esgotado")
			default:
				d.qrCode = ""
				d.qrExpiresAt = time.Time{}
				d.pairState = "error"
				if evt.Error != nil {
					d.pairErr = evt.Error.Error()
				} else {
					d.pairErr = evt.Event
				}
				log.Printf("[wppd] evento de pareamento: %s (%v)", evt.Event, evt.Error)
			}
			d.pairMu.Unlock()
		}
	}()
	return nil
}

func (d *Daemon) PairWithPhone(ctx context.Context, phone string) (string, error) {
	if d.cli.Store.ID != nil {
		return "", errors.New("já está pareado; use 'wpp status'")
	}
	digits := localstore.DigitsOnly(phone)
	if len(digits) < 10 {
		return "", errors.New("telefone inválido (informe com DDI+DDD, ex: 5511999998888)")
	}
	if len(digits) == 10 || len(digits) == 11 {
		digits = "55" + digits
	}

	if err := d.StartPairing(); err != nil {
		return "", err
	}

	// Aguarda a conexão WebSocket de login ficar pronta (primeiro QR emitido)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st := d.QRState()
		if st.Code != "" || st.Paired {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if d.cli.Store.ID != nil {
		return "", errors.New("pareamento já foi concluído")
	}

	code, err := d.cli.PairPhone(ctx, digits, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err != nil {
		return "", fmt.Errorf("PairPhone: %w", err)
	}
	return code, nil
}

func (d *Daemon) Logout(ctx context.Context) error {
	if d.cli.Store.ID == nil {
		return nil
	}
	err := d.cli.Logout(ctx)
	d.cli.Disconnect()
	d.mu.Lock()
	d.connected = false
	d.loggedIn = false
	d.state = "unpaired"
	d.lastEvent = "manual_logout"
	d.lastEventAt = time.Now().Unix()
	d.mu.Unlock()
	return err
}

func (d *Daemon) SyncMetadata(ctx context.Context) (int, int, error) {
	if err := d.requireLoggedIn(); err != nil {
		return 0, 0, err
	}
	contactsSynced := 0
	allContacts, err := d.cli.Store.Contacts.GetAllContacts(ctx)
	if err == nil {
		for jid, info := range allContacts {
			canonJID, lidJID := d.canonicalizeJID(ctx, jid, types.EmptyJID)
			_ = d.db.UpsertContact(localstore.Contact{
				JID:          canonJID,
				LIDJID:       lidJID,
				Phone:        localstore.PhoneFromJID(canonJID),
				FullName:     info.FullName,
				FirstName:    info.FirstName,
				PushName:     info.PushName,
				BusinessName: info.BusinessName,
			})
			contactsSynced++
		}
	}

	groupsSynced := 0
	groups, err := d.cli.GetJoinedGroups(ctx)
	if err == nil {
		for _, g := range groups {
			_ = d.db.UpsertChat(localstore.Chat{
				JID:     g.JID.ToNonAD().String(),
				Name:    g.Name,
				IsGroup: true,
			})
			groupsSynced++
		}
	}

	d.mu.Lock()
	d.lastSyncAt = time.Now().Unix()
	d.mu.Unlock()
	log.Printf("[wppd] metadados sincronizados: %d contatos, %d grupos", contactsSynced, groupsSynced)
	return contactsSynced, groupsSynced, nil
}

func (d *Daemon) ResolveTarget(ctx context.Context, contactQuery string, strict bool) (localstore.Candidate, error) {
	cand, err := d.db.ResolveContact(contactQuery, strict)
	if err == nil {
		return cand, nil
	}
	if !errors.Is(err, localstore.ErrNotFound) {
		return localstore.Candidate{}, err
	}

	// Se for número puro de telefone e ainda não estiver no cache local, resolve via WhatsApp (resolve 9º dígito BR!)
	q := strings.TrimSpace(contactQuery)
	digits := localstore.DigitsOnly(q)
	if len(digits) >= 10 && strings.Trim(q, "0123456789+-() .") == "" && d.cli.IsLoggedIn() {
		var probes []string
		for _, c := range localstore.NormalizeBRPhoneCandidates(digits) {
			probes = append(probes, "+"+c)
		}
		if len(probes) > 0 {
			resp, werr := d.cli.IsOnWhatsApp(ctx, probes)
			if werr == nil {
				for _, item := range resp {
					if item.IsIn && (!item.JID.IsEmpty() || !item.PhoneNumber.IsEmpty()) {
						fallback := item.Query
						if fallback == "" {
							fallback = digits
						}
						jidStr, phone := d.resolveIsOnWhatsAppJID(ctx, item, fallback)
						if jidStr != "" {
							return localstore.Candidate{
								JID:    jidStr,
								Phone:  phone,
								Name:   d.db.LookupDisplayName(jidStr),
								Source: "whatsapp_lookup",
							}, nil
						}
					}
				}
			}
		}
	}
	return localstore.Candidate{}, err
}

func (d *Daemon) SendText(ctx context.Context, contactQuery string, text string, replyToID string) (SendResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return SendResult{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return SendResult{}, errors.New("texto da mensagem vazio")
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return SendResult{}, err
	}

	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return SendResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	var waMsg *waE2E.Message
	var quotedBody string
	if strings.TrimSpace(replyToID) != "" {
		var ctxInfo *waE2E.ContextInfo
		ctxInfo, quotedBody = d.buildReplyContextInfo(target.JID, replyToID)
		waMsg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(text),
				ContextInfo: ctxInfo,
			},
		}
	} else {
		waMsg = &waE2E.Message{Conversation: proto.String(text)}
	}

	resp, err := d.cli.SendMessage(ctx, targetJID, waMsg)
	if err != nil {
		return SendResult{}, fmt.Errorf("enviar mensagem: %w", err)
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
		MsgType:      "text",
		Body:         text,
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

func (d *Daemon) reconnectWatchdog() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			if d.cli.Store.ID == nil {
				continue
			}
			d.mu.RLock()
			st := d.state
			d.mu.RUnlock()
			if st == "logged_out" || st == "stream_replaced" {
				continue
			}
			if !d.cli.IsConnected() {
				log.Printf("[wppd] watchdog detectou desconexão; reconectando...")
				d.setState("reconnecting", "watchdog_reconnect")
				if err := d.cli.Connect(); err != nil {
					log.Printf("[wppd] watchdog falhou ao reconectar: %v", err)
				}
			}
		}
	}
}

func (d *Daemon) setState(state, eventName string) {
	d.mu.Lock()
	d.state = state
	d.lastEvent = eventName
	d.lastEventAt = time.Now().Unix()
	d.mu.Unlock()
}

func (d *Daemon) onEvent(rawEvt any) {
	ctx := context.Background()
	switch evt := rawEvt.(type) {
	case *events.Connected:
		d.mu.Lock()
		d.connected = true
		d.loggedIn = true
		d.state = "connected"
		d.lastEvent = "connected"
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		log.Printf("[wppd] conectado ao WhatsApp (%s)", d.cli.Store.ID)
		go func() {
			time.Sleep(2 * time.Second)
			_, _, _ = d.SyncMetadata(context.Background())
		}()

	case *events.Disconnected:
		d.mu.Lock()
		d.connected = false
		if d.state != "logged_out" {
			d.state = "disconnected"
		}
		d.lastEvent = "disconnected"
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		log.Printf("[wppd] desconectado do WhatsApp (auto-reconnect ativo)")

	case *events.StreamReplaced:
		d.mu.Lock()
		d.connected = false
		d.state = "stream_replaced"
		d.lastEvent = "stream_replaced"
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		log.Printf("[wppd] sessão substituída por outra conexão")

	case *events.LoggedOut:
		d.mu.Lock()
		d.connected = false
		d.loggedIn = false
		d.state = "logged_out"
		d.lastEvent = fmt.Sprintf("logged_out:%s", evt.Reason)
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		log.Printf("[wppd] aparelho desconectado pelo celular: %v", evt.Reason)

	case *events.Message:
		d.mu.Lock()
		d.lastEvent = "message"
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		d.handleMessage(ctx, evt)

	case *events.HistorySync:
		d.mu.Lock()
		d.lastEvent = "history_sync"
		d.lastEventAt = time.Now().Unix()
		d.mu.Unlock()
		d.handleHistorySync(ctx, evt)

	case *events.PushName:
		canonJID, lidJID := d.canonicalizeJID(ctx, evt.JID, types.EmptyJID)
		_ = d.db.UpsertContact(localstore.Contact{
			JID:      canonJID,
			LIDJID:   lidJID,
			PushName: evt.NewPushName,
		})

	case *events.Contact:
		if evt.Action != nil {
			canonJID, lidJID := d.canonicalizeJID(ctx, evt.JID, types.EmptyJID)
			_ = d.db.UpsertContact(localstore.Contact{
				JID:       canonJID,
				LIDJID:    lidJID,
				FullName:  evt.Action.GetFullName(),
				FirstName: evt.Action.GetFirstName(),
			})
		}

	case *events.GroupInfo:
		if evt.Name != nil {
			_ = d.db.UpsertChat(localstore.Chat{
				JID:     evt.JID.ToNonAD().String(),
				Name:    evt.Name.Name,
				IsGroup: true,
			})
		}

	case *events.JoinedGroup:
		_ = d.db.UpsertChat(localstore.Chat{
			JID:     evt.JID.ToNonAD().String(),
			Name:    evt.Name,
			IsGroup: true,
		})
	}
}

func (d *Daemon) handleHistorySync(ctx context.Context, evt *events.HistorySync) {
	if evt == nil || evt.Data == nil {
		return
	}
	for _, pn := range evt.Data.GetPushnames() {
		jid, err := types.ParseJID(pn.GetID())
		if err != nil {
			continue
		}
		canonJID, lidJID := d.canonicalizeJID(ctx, jid, types.EmptyJID)
		_ = d.db.UpsertContact(localstore.Contact{
			JID:      canonJID,
			LIDJID:   lidJID,
			PushName: pn.GetPushname(),
		})
	}

	savedMsgs := 0
	for _, conv := range evt.Data.GetConversations() {
		savedMsgs += d.ingestConversation(ctx, conv)
	}
	d.mu.Lock()
	d.lastSyncAt = time.Now().Unix()
	d.mu.Unlock()
	log.Printf("[wppd] history sync (%s): %d conversas, %d mensagens salvas",
		evt.Data.GetSyncType().String(), len(evt.Data.GetConversations()), savedMsgs)
}

func (d *Daemon) ingestConversation(ctx context.Context, conv *waHistorySync.Conversation) int {
	rawID := conv.GetID()
	if rawID == "" || strings.HasSuffix(rawID, "@broadcast") || strings.HasSuffix(rawID, "@newsletter") {
		return 0
	}
	chatJID, err := types.ParseJID(rawID)
	if err != nil {
		return 0
	}

	var altJID types.JID
	if pn := conv.GetPnJID(); pn != "" {
		if parsed, perr := types.ParseJID(pn); perr == nil {
			altJID = parsed
		}
	}
	if lid := conv.GetLidJID(); lid != "" && altJID.IsEmpty() {
		if parsed, perr := types.ParseJID(lid); perr == nil {
			altJID = parsed
		}
	}
	canonJID, lidJID := d.canonicalizeJID(ctx, chatJID, altJID)
	if lid := conv.GetLidJID(); lid != "" && lidJID == "" {
		lidJID = lid
	}

	isGroup := chatJID.Server == types.GroupServer
	convName := conv.GetName()
	if convName == "" {
		convName = conv.GetDisplayName()
	}

	_ = d.db.UpsertChat(localstore.Chat{
		JID:         canonJID,
		LIDJID:      lidJID,
		Phone:       localstore.PhoneFromJID(canonJID),
		Name:        convName,
		IsGroup:     isGroup,
		LastTS:      int64(conv.GetConversationTimestamp()),
		UnreadCount: int(conv.GetUnreadCount()),
	})

	count := 0
	for _, hm := range conv.GetMessages() {
		if hm == nil || hm.GetMessage() == nil {
			continue
		}
		parsedEvt, perr := d.cli.ParseWebMessage(chatJID, hm.GetMessage())
		if perr != nil || parsedEvt == nil {
			continue
		}
		if d.handleMessageWithHint(ctx, parsedEvt, canonJID, lidJID, convName) {
			count++
		}
	}
	return count
}

func (d *Daemon) handleMessage(ctx context.Context, evt *events.Message) {
	if evt == nil || evt.Message == nil {
		return
	}
	chat := evt.Info.Chat
	if chat.Server == types.BroadcastServer || chat.Server == types.NewsletterServer {
		return
	}
	alt := evt.Info.RecipientAlt
	if !evt.Info.IsFromMe && !evt.Info.IsGroup && !evt.Info.SenderAlt.IsEmpty() {
		alt = evt.Info.SenderAlt
	}
	canonJID, lidJID := d.canonicalizeJID(ctx, chat, alt)
	d.handleMessageWithHint(ctx, evt, canonJID, lidJID, "")
}

func (d *Daemon) handleMessageWithHint(ctx context.Context, evt *events.Message, canonChatJID, chatLID, chatNameHint string) bool {
	if evt == nil || evt.Message == nil {
		return false
	}
	msg, unwrappedViewOnce := unwrapMessageWithFlags(evt.Message)
	if msg == nil {
		return false
	}
	isViewOnce := evt.IsViewOnce || unwrappedViewOnce

	// Edições ou exclusões via ProtocolMessage
	if pm := msg.GetProtocolMessage(); pm != nil {
		targetID := pm.GetKey().GetID()
		switch pm.GetType() {
		case waE2E.ProtocolMessage_REVOKE:
			if targetID != "" {
				_ = d.db.MarkMessageRevoked(canonChatJID, targetID)
			}
			return false
		case waE2E.ProtocolMessage_MESSAGE_EDIT:
			if edited, editVO := unwrapMessageWithFlags(pm.GetEditedMessage()); edited != nil && targetID != "" {
				ext := extractMessageContent(edited, editVO)
				if ext.body != "" {
					_ = d.db.MarkMessageEdited(canonChatJID, targetID, ext.body)
				}
			}
			return false
		default:
			return false
		}
	}

	senderCanon, senderLID := d.canonicalizeJID(ctx, evt.Info.Sender, evt.Info.SenderAlt)
	rawSenderJID := ""
	if !evt.Info.Sender.IsEmpty() {
		rawSenderJID = evt.Info.Sender.ToNonAD().String()
	}

	senderName := evt.Info.PushName
	if evt.Info.IsFromMe {
		senderName = "Você"
	} else {
		if senderName != "" {
			_ = d.db.UpsertContact(localstore.Contact{
				JID:      senderCanon,
				LIDJID:   senderLID,
				PushName: senderName,
			})
		}
		if looked := d.db.LookupDisplayName(senderCanon); looked != "" {
			senderName = looked
		}
	}

	ts := evt.Info.Timestamp.Unix()
	if ts == 0 {
		ts = time.Now().Unix()
	}

	// Reações são armazenadas na tabela reactions (sem poluir o histórico de mensagens)
	if rm := msg.GetReactionMessage(); rm != nil {
		targetID := rm.GetKey().GetID()
		if targetID != "" {
			reacTS := ts
			if rm.GetSenderTimestampMS() > 0 {
				reacTS = rm.GetSenderTimestampMS() / 1000
			}
			reacSender := senderCanon
			if reacSender == "" {
				reacSender = rawSenderJID
			}
			_ = d.db.UpsertReaction(canonChatJID, targetID, reacSender, senderName, rm.GetText(), reacTS)
		}
		return false
	}

	ext := extractMessageContent(msg, isViewOnce)
	if ext.body == "" {
		return false
	}

	pushNameForChat := ""
	if !evt.Info.IsGroup && !evt.Info.IsFromMe && evt.Info.PushName != "" {
		pushNameForChat = evt.Info.PushName
	}

	var mediaSeconds uint32
	var isPTT bool
	if ext.mediaMeta != nil {
		mediaSeconds = ext.mediaMeta.Seconds
		isPTT = ext.mediaMeta.PTT
	}

	err := d.db.SaveMessage(localstore.Message{
		ID:            evt.Info.ID,
		ChatJID:       canonChatJID,
		SenderJID:     senderCanon,
		RawSenderJID:  rawSenderJID,
		SenderName:    senderName,
		FromMe:        evt.Info.IsFromMe,
		Timestamp:     ts,
		MsgType:       ext.msgType,
		Body:          ext.body,
		QuotedID:      ext.quotedID,
		QuotedBody:    ext.quotedBody,
		MediaMime:     ext.mediaMime,
		MediaFilename: ext.mediaFilename,
		MediaMeta:     ext.mediaMeta,
		MediaSeconds:  mediaSeconds,
		IsPTT:         isPTT,
		Edited:        evt.IsEdit,
	}, chatLID, evt.Info.IsGroup, chatNameHint, pushNameForChat)
	return err == nil
}

func (d *Daemon) resolveIsOnWhatsAppJID(ctx context.Context, item types.IsOnWhatsAppResponse, fallbackDigits string) (jidStr, phone string) {
	primary := item.JID
	alt := item.PhoneNumber
	if primary.IsEmpty() {
		primary = item.PhoneNumber
		alt = types.EmptyJID
	}
	if !primary.IsEmpty() {
		jidStr, _ = d.canonicalizeJID(ctx, primary, alt)
		phone = localstore.PhoneFromJID(jidStr)
	}
	if phone == "" && !item.PhoneNumber.IsEmpty() && item.PhoneNumber.Server == types.DefaultUserServer {
		phone = item.PhoneNumber.User
	}
	if phone == "" {
		phone = localstore.DigitsOnly(fallbackDigits)
	}
	return jidStr, phone
}

func (d *Daemon) canonicalizeJID(ctx context.Context, primary, alt types.JID) (canon string, lid string) {
	p := primary.ToNonAD()
	a := alt.ToNonAD()

	if p.Server == types.GroupServer || p.Server == types.BroadcastServer || p.Server == types.NewsletterServer {
		return p.String(), ""
	}
	if p.Server == types.DefaultUserServer {
		if a.Server == types.HiddenUserServer {
			return p.String(), a.String()
		}
		if d.cli != nil && d.cli.Store != nil && d.cli.Store.LIDs != nil {
			if foundLID, err := d.cli.Store.LIDs.GetLIDForPN(ctx, p); err == nil && !foundLID.IsEmpty() {
				return p.String(), foundLID.ToNonAD().String()
			}
		}
		return p.String(), ""
	}
	if p.Server == types.HiddenUserServer {
		lid = p.String()
		if a.Server == types.DefaultUserServer {
			return a.String(), lid
		}
		if d.cli != nil && d.cli.Store != nil && d.cli.Store.LIDs != nil {
			if pn, err := d.cli.Store.LIDs.GetPNForLID(ctx, p); err == nil && !pn.IsEmpty() {
				return pn.ToNonAD().String(), lid
			}
		}
		return lid, lid
	}
	return p.String(), ""
}

func unwrapMessage(m *waE2E.Message) *waE2E.Message {
	unwrapped, _ := unwrapMessageWithFlags(m)
	return unwrapped
}

func unwrapMessageWithFlags(m *waE2E.Message) (*waE2E.Message, bool) {
	viewOnce := false
	for i := 0; i < 8 && m != nil; i++ {
		switch {
		case m.GetEphemeralMessage().GetMessage() != nil:
			m = m.GetEphemeralMessage().GetMessage()
		case m.GetViewOnceMessage().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessage().GetMessage()
		case m.GetViewOnceMessageV2().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessageV2().GetMessage()
		case m.GetViewOnceMessageV2Extension().GetMessage() != nil:
			viewOnce = true
			m = m.GetViewOnceMessageV2Extension().GetMessage()
		case m.GetDocumentWithCaptionMessage().GetMessage() != nil:
			m = m.GetDocumentWithCaptionMessage().GetMessage()
		case m.GetEditedMessage().GetMessage() != nil:
			m = m.GetEditedMessage().GetMessage()
		default:
			return m, viewOnce
		}
	}
	return m, viewOnce
}

func extractQuoted(ci *waE2E.ContextInfo) (string, string) {
	if ci == nil {
		return "", ""
	}
	qid := ci.GetStanzaID()
	if qm := ci.GetQuotedMessage(); qm != nil {
		unwrapped, vo := unwrapMessageWithFlags(qm)
		ext := extractMessageContent(unwrapped, vo)
		return qid, ext.body
	}
	return qid, ""
}

type extractedContent struct {
	msgType       string
	body          string
	quotedID      string
	quotedBody    string
	mediaMime     string
	mediaFilename string
	mediaMeta     *localstore.MediaMeta
}

func extractMessageContent(m *waE2E.Message, viewOnceHint bool) extractedContent {
	if m == nil {
		return extractedContent{}
	}
	switch {
	case m.GetConversation() != "":
		return extractedContent{msgType: "text", body: m.GetConversation()}
	case m.GetExtendedTextMessage() != nil:
		et := m.GetExtendedTextMessage()
		qid, qbody := extractQuoted(et.GetContextInfo())
		return extractedContent{msgType: "text", body: et.GetText(), quotedID: qid, quotedBody: qbody}
	case m.GetImageMessage() != nil:
		im := m.GetImageMessage()
		qid, qbody := extractQuoted(im.GetContextInfo())
		vo := viewOnceHint || im.GetViewOnce()
		mm := &localstore.MediaMeta{
			MediaType:     "image",
			URL:           im.GetURL(),
			DirectPath:    im.GetDirectPath(),
			MediaKey:      im.GetMediaKey(),
			FileEncSHA256: im.GetFileEncSHA256(),
			FileSHA256:    im.GetFileSHA256(),
			FileLength:    im.GetFileLength(),
			MimeType:      im.GetMimetype(),
			Caption:       im.GetCaption(),
			Width:         im.GetWidth(),
			Height:        im.GetHeight(),
			ViewOnce:      vo,
		}
		return extractedContent{
			msgType:    "image",
			body:       formatMediaBody("imagem", im.GetCaption(), ""),
			quotedID:   qid,
			quotedBody: qbody,
			mediaMime:  im.GetMimetype(),
			mediaMeta:  mm,
		}
	case m.GetVideoMessage() != nil || m.GetPtvMessage() != nil:
		vm := m.GetVideoMessage()
		label := "vídeo"
		if vm == nil {
			vm = m.GetPtvMessage()
			label = "nota de vídeo"
		}
		qid, qbody := extractQuoted(vm.GetContextInfo())
		vo := viewOnceHint || vm.GetViewOnce()
		mm := &localstore.MediaMeta{
			MediaType:     "video",
			URL:           vm.GetURL(),
			DirectPath:    vm.GetDirectPath(),
			MediaKey:      vm.GetMediaKey(),
			FileEncSHA256: vm.GetFileEncSHA256(),
			FileSHA256:    vm.GetFileSHA256(),
			FileLength:    vm.GetFileLength(),
			MimeType:      vm.GetMimetype(),
			Caption:       vm.GetCaption(),
			Seconds:       vm.GetSeconds(),
			Width:         vm.GetWidth(),
			Height:        vm.GetHeight(),
			ViewOnce:      vo,
		}
		return extractedContent{
			msgType:    "video",
			body:       formatMediaBody(label, vm.GetCaption(), ""),
			quotedID:   qid,
			quotedBody: qbody,
			mediaMime:  vm.GetMimetype(),
			mediaMeta:  mm,
		}
	case m.GetAudioMessage() != nil:
		am := m.GetAudioMessage()
		qid, qbody := extractQuoted(am.GetContextInfo())
		label := "áudio"
		if am.GetPTT() {
			label = "nota de voz"
		}
		body := fmt.Sprintf("[%s]", label)
		if sec := am.GetSeconds(); sec > 0 {
			body = fmt.Sprintf("[%s %ds]", label, sec)
		}
		vo := viewOnceHint || am.GetViewOnce()
		mm := &localstore.MediaMeta{
			MediaType:     "audio",
			URL:           am.GetURL(),
			DirectPath:    am.GetDirectPath(),
			MediaKey:      am.GetMediaKey(),
			FileEncSHA256: am.GetFileEncSHA256(),
			FileSHA256:    am.GetFileSHA256(),
			FileLength:    am.GetFileLength(),
			MimeType:      am.GetMimetype(),
			Seconds:       am.GetSeconds(),
			PTT:           am.GetPTT(),
			ViewOnce:      vo,
		}
		return extractedContent{
			msgType:    "audio",
			body:       body,
			quotedID:   qid,
			quotedBody: qbody,
			mediaMime:  am.GetMimetype(),
			mediaMeta:  mm,
		}
	case m.GetDocumentMessage() != nil:
		dm := m.GetDocumentMessage()
		qid, qbody := extractQuoted(dm.GetContextInfo())
		fn := dm.GetFileName()
		if fn == "" {
			fn = dm.GetTitle()
		}
		mm := &localstore.MediaMeta{
			MediaType:     "document",
			URL:           dm.GetURL(),
			DirectPath:    dm.GetDirectPath(),
			MediaKey:      dm.GetMediaKey(),
			FileEncSHA256: dm.GetFileEncSHA256(),
			FileSHA256:    dm.GetFileSHA256(),
			FileLength:    dm.GetFileLength(),
			MimeType:      dm.GetMimetype(),
			Filename:      fn,
			Caption:       dm.GetCaption(),
			ViewOnce:      viewOnceHint,
		}
		return extractedContent{
			msgType:       "document",
			body:          formatMediaBody("documento", dm.GetCaption(), fn),
			quotedID:      qid,
			quotedBody:    qbody,
			mediaMime:     dm.GetMimetype(),
			mediaFilename: fn,
			mediaMeta:     mm,
		}
	case m.GetStickerMessage() != nil:
		sm := m.GetStickerMessage()
		qid, qbody := extractQuoted(sm.GetContextInfo())
		mm := &localstore.MediaMeta{
			MediaType:     "sticker",
			URL:           sm.GetURL(),
			DirectPath:    sm.GetDirectPath(),
			MediaKey:      sm.GetMediaKey(),
			FileEncSHA256: sm.GetFileEncSHA256(),
			FileSHA256:    sm.GetFileSHA256(),
			FileLength:    sm.GetFileLength(),
			MimeType:      sm.GetMimetype(),
			Width:         sm.GetWidth(),
			Height:        sm.GetHeight(),
		}
		return extractedContent{
			msgType:    "sticker",
			body:       "[figurinha]",
			quotedID:   qid,
			quotedBody: qbody,
			mediaMime:  sm.GetMimetype(),
			mediaMeta:  mm,
		}
	case m.GetContactMessage() != nil:
		cm := m.GetContactMessage()
		qid, qbody := extractQuoted(cm.GetContextInfo())
		return extractedContent{msgType: "contact", body: fmt.Sprintf("[contato: %s]", cm.GetDisplayName()), quotedID: qid, quotedBody: qbody}
	case m.GetContactsArrayMessage() != nil:
		ca := m.GetContactsArrayMessage()
		return extractedContent{msgType: "contact", body: fmt.Sprintf("[contatos: %s (%d)]", ca.GetDisplayName(), len(ca.GetContacts()))}
	case m.GetLocationMessage() != nil:
		lm := m.GetLocationMessage()
		qid, qbody := extractQuoted(lm.GetContextInfo())
		name := strings.TrimSpace(lm.GetName())
		body := fmt.Sprintf("[localização: %.5f, %.5f]", lm.GetDegreesLatitude(), lm.GetDegreesLongitude())
		if name != "" {
			body = fmt.Sprintf("[localização: %s (%.5f, %.5f)]", name, lm.GetDegreesLatitude(), lm.GetDegreesLongitude())
		}
		return extractedContent{msgType: "location", body: body, quotedID: qid, quotedBody: qbody}
	case m.GetLiveLocationMessage() != nil:
		lm := m.GetLiveLocationMessage()
		return extractedContent{msgType: "location", body: fmt.Sprintf("[localização ao vivo: %.5f, %.5f]", lm.GetDegreesLatitude(), lm.GetDegreesLongitude())}
	case m.GetPollCreationMessage() != nil:
		return extractPollContent(m.GetPollCreationMessage())
	case m.GetPollCreationMessageV2() != nil:
		return extractPollContent(m.GetPollCreationMessageV2())
	case m.GetPollCreationMessageV3() != nil:
		return extractPollContent(m.GetPollCreationMessageV3())
	default:
		return extractedContent{}
	}
}

func extractPollContent(pm *waE2E.PollCreationMessage) extractedContent {
	if pm == nil {
		return extractedContent{}
	}
	qid, qbody := extractQuoted(pm.GetContextInfo())
	var opts []string
	for _, o := range pm.GetOptions() {
		if name := strings.TrimSpace(o.GetOptionName()); name != "" {
			opts = append(opts, name)
		}
	}
	body := fmt.Sprintf("[enquete: %s]", pm.GetName())
	if len(opts) > 0 {
		body = fmt.Sprintf("[enquete: %s] (%s)", pm.GetName(), strings.Join(opts, " | "))
	}
	return extractedContent{msgType: "poll", body: body, quotedID: qid, quotedBody: qbody}
}

func formatMediaBody(kind, caption, filename string) string {
	tag := "[" + kind + "]"
	if filename != "" {
		tag = fmt.Sprintf("[%s: %s]", kind, filename)
	}
	caption = strings.TrimSpace(caption)
	if caption != "" {
		return tag + " " + caption
	}
	return tag
}
