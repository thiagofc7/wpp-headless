package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	localstore "github.com/thiagofc7/wpp-headless/internal/store"
	"github.com/thiagofc7/wpp-headless/internal/wa"
)

const maxBase64Bytes = 25 * 1024 * 1024 // 25 MiB

type Server struct {
	daemon *wa.Daemon
	token  string
	http   *http.Server
}

func LoadOrCreateToken(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	tokenPath := filepath.Join(dataDir, "api.token")
	if b, err := os.ReadFile(tokenPath); err == nil {
		tok := strings.TrimSpace(string(b))
		if len(tok) >= 32 {
			return tok, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw)
	if err := os.WriteFile(tokenPath, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

func NewServer(listenAddr string, daemon *wa.Daemon, token string) *Server {
	s := &Server{
		daemon: daemon,
		token:  token,
	}
	mux := http.NewServeMux()

	// Sessão, status e sincronização
	mux.HandleFunc("GET /v1/status", s.auth(s.handleStatus))
	mux.HandleFunc("POST /v1/pair/start", s.auth(s.handlePairStart))
	mux.HandleFunc("GET /v1/pair/qr", s.auth(s.handlePairQR))
	mux.HandleFunc("POST /v1/pair/phone", s.auth(s.handlePairPhone))
	mux.HandleFunc("POST /v1/sync", s.auth(s.handleSync))
	mux.HandleFunc("POST /v1/logout", s.auth(s.handleLogout))

	// Leitura, busca e contatos
	mux.HandleFunc("GET /v1/chats", s.auth(s.handleChats))
	mux.HandleFunc("GET /v1/messages", s.auth(s.handleMessages))
	mux.HandleFunc("GET /v1/search", s.auth(s.handleSearch))
	mux.HandleFunc("GET /v1/contacts", s.auth(s.handleContacts))

	// Envio e ações em mensagens
	mux.HandleFunc("POST /v1/send", s.auth(s.handleSend))
	mux.HandleFunc("POST /v1/send-file", s.auth(s.handleSendFile))
	mux.HandleFunc("POST /v1/send-audio", s.auth(s.handleSendAudio))
	mux.HandleFunc("POST /v1/send-location", s.auth(s.handleSendLocation))
	mux.HandleFunc("POST /v1/send-contact", s.auth(s.handleSendContact))
	mux.HandleFunc("POST /v1/messages/edit", s.auth(s.handleEditMessage))
	mux.HandleFunc("POST /v1/messages/delete", s.auth(s.handleDeleteMessage))
	mux.HandleFunc("POST /v1/messages/react", s.auth(s.handleReactMessage))
	mux.HandleFunc("POST /v1/messages/forward", s.auth(s.handleForwardMessage))
	mux.HandleFunc("POST /v1/messages/mark-read", s.auth(s.handleMarkRead))
	mux.HandleFunc("POST /v1/polls/create", s.auth(s.handleCreatePoll))
	mux.HandleFunc("POST /v1/polls/vote", s.auth(s.handleVotePoll))
	mux.HandleFunc("POST /v1/chat-presence", s.auth(s.handleChatPresence))
	mux.HandleFunc("POST /v1/presence", s.auth(s.handlePresence))
	mux.HandleFunc("POST /v1/history/request", s.auth(s.handleHistoryRequest))

	// Mídia (download 100% local + manutenção do cache)
	mux.HandleFunc("POST /v1/media/download", s.auth(s.handleDownloadMedia))
	mux.HandleFunc("POST /v1/media/prune", s.auth(s.handlePruneMedia))

	// Grupos
	mux.HandleFunc("GET /v1/groups/info", s.auth(s.handleGroupInfo))
	mux.HandleFunc("POST /v1/groups/create", s.auth(s.handleGroupCreate))
	mux.HandleFunc("POST /v1/groups/name", s.auth(s.handleGroupName))
	mux.HandleFunc("POST /v1/groups/topic", s.auth(s.handleGroupTopic))
	mux.HandleFunc("POST /v1/groups/photo", s.auth(s.handleGroupPhoto))
	mux.HandleFunc("POST /v1/groups/participants", s.auth(s.handleGroupParticipants))
	mux.HandleFunc("POST /v1/groups/invite-link", s.auth(s.handleGroupInviteLink))
	mux.HandleFunc("POST /v1/groups/join", s.auth(s.handleGroupJoin))
	mux.HandleFunc("POST /v1/groups/leave", s.auth(s.handleGroupLeave))
	mux.HandleFunc("POST /v1/groups/settings", s.auth(s.handleGroupSettings))

	// Perfis, verificação de números e bloqueios
	mux.HandleFunc("GET /v1/profile", s.auth(s.handleProfile))
	mux.HandleFunc("POST /v1/check-phones", s.auth(s.handleCheckPhones))
	mux.HandleFunc("GET /v1/blocklist", s.auth(s.handleGetBlocklist))
	mux.HandleFunc("POST /v1/blocklist", s.auth(s.handleUpdateBlocklist))

	// Gestão de conversas (arquivar, fixar, silenciar, não lida, temporárias)
	mux.HandleFunc("POST /v1/chats/archive", s.auth(s.handleChatArchive))
	mux.HandleFunc("POST /v1/chats/pin", s.auth(s.handleChatPin))
	mux.HandleFunc("POST /v1/chats/mute", s.auth(s.handleChatMute))
	mux.HandleFunc("POST /v1/chats/unread", s.auth(s.handleChatUnread))
	mux.HandleFunc("POST /v1/chats/disappearing", s.auth(s.handleChatDisappearing))

	s.http = &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

func (s *Server) ListenAndServe() error {
	return s.http.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.http.Shutdown(ctx)
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hdr := r.Header.Get("Authorization")
		const prefix = "Bearer "
		if !strings.HasPrefix(hdr, prefix) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "token ausente"})
			return
		}
		given := strings.TrimPrefix(hdr, prefix)
		if subtle.ConstantTimeCompare([]byte(given), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "token inválido"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.daemon.Status())
}

func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if err := s.daemon.StartPairing(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, s.daemon.QRState())
}

func (s *Server) handlePairQR(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.daemon.QRState())
}

func (s *Server) handlePairPhone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Phone string `json:"phone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	code, err := s.daemon.PairWithPhone(r.Context(), req.Phone)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": code})
}

func (s *Server) handleChats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseInt(q.Get("limit"), 30)
	search := q.Get("q")
	onlyGroups := q.Get("groups") == "1" || q.Get("groups") == "true"
	onlyUnread := q.Get("unread") == "1" || q.Get("unread") == "true"

	chats, err := s.daemon.DB().ListChats(limit, search, onlyGroups, onlyUnread)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"chats": chats, "count": len(chats)})
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	contact := strings.TrimSpace(q.Get("contact"))
	if contact == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parâmetro 'contact' é obrigatório"})
		return
	}
	limit := parseInt(q.Get("limit"), 30)
	strict := q.Get("first") != "1" && q.Get("first") != "true"
	sinceTS := parseSince(q.Get("since"))

	cand, err := s.daemon.ResolveTarget(r.Context(), contact, strict)
	if err != nil {
		if errors.Is(err, localstore.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("conversa %q não encontrada", contact)})
			return
		}
		writeDaemonError(w, err, http.StatusInternalServerError)
		return
	}

	msgs, err := s.daemon.DB().GetMessages(cand.JID, limit, sinceTS)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chat":     cand,
		"messages": msgs,
		"count":    len(msgs),
	})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	if text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parâmetro 'q' é obrigatório"})
		return
	}
	limit := parseInt(q.Get("limit"), 30)
	chatJID := ""
	if c := strings.TrimSpace(q.Get("contact")); c != "" {
		cand, err := s.daemon.ResolveTarget(r.Context(), c, false)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("conversa %q não encontrada", c)})
			return
		}
		chatJID = cand.JID
	}
	msgs, err := s.daemon.DB().SearchMessages(text, chatJID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "count": len(msgs)})
}

func (s *Server) handleContacts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseInt(q.Get("limit"), 50)
	contacts, err := s.daemon.DB().ListContacts(q.Get("q"), limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"contacts": contacts, "count": len(contacts)})
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Text    string `json:"text"`
		ReplyTo string `json:"reply_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendText(r.Context(), req.Contact, req.Text, req.ReplyTo)
	if err != nil {
		if errors.Is(err, localstore.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("contato %q não encontrado", req.Contact)})
			return
		}
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendFile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact    string `json:"contact"`
		Path       string `json:"path"`
		Caption    string `json:"caption"`
		ReplyTo    string `json:"reply_to"`
		AsDocument bool   `json:"as_document"`
		ViewOnce   bool   `json:"view_once"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendFileWithOptions(r.Context(), req.Contact, req.Path, wa.SendFileOptions{
		Caption:    req.Caption,
		ReplyToID:  req.ReplyTo,
		AsDocument: req.AsDocument,
		ViewOnce:   req.ViewOnce,
	})
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendAudio(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Path    string `json:"path"`
		PTT     *bool  `json:"ptt"`
		ReplyTo string `json:"reply_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	ptt := true
	if req.PTT != nil {
		ptt = *req.PTT
	}
	res, err := s.daemon.SendAudio(r.Context(), req.Contact, req.Path, ptt, req.ReplyTo)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendLocation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string   `json:"contact"`
		Lat     *float64 `json:"lat"`
		Lon     *float64 `json:"lon"`
		Name    string   `json:"name"`
		Address string   `json:"address"`
		ReplyTo string   `json:"reply_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	if req.Lat == nil || req.Lon == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "campos 'lat' e 'lon' são obrigatórios"})
		return
	}
	res, err := s.daemon.SendLocation(r.Context(), req.Contact, *req.Lat, *req.Lon, req.Name, req.Address, req.ReplyTo)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendContact(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact  string `json:"contact"`
		FullName string `json:"full_name"`
		Phone    string `json:"phone"`
		ReplyTo  string `json:"reply_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendContactCard(r.Context(), req.Contact, req.FullName, req.Phone, req.ReplyTo)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEditMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact   string `json:"contact"`
		MessageID string `json:"message_id"`
		Text      string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.EditMessage(r.Context(), req.Contact, req.MessageID, req.Text)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact     string `json:"contact"`
		MessageID   string `json:"message_id"`
		ForEveryone *bool  `json:"for_everyone"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	forEveryone := true
	if req.ForEveryone != nil {
		forEveryone = *req.ForEveryone
	}
	res, err := s.daemon.DeleteMessage(r.Context(), req.Contact, req.MessageID, forEveryone)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReactMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact   string `json:"contact"`
		MessageID string `json:"message_id"`
		Emoji     string `json:"emoji"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.ReactMessage(r.Context(), req.Contact, req.MessageID, req.Emoji)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleForwardMessage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FromContact string `json:"from_contact"`
		MessageID   string `json:"message_id"`
		ToContact   string `json:"to_contact"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.ForwardMessage(r.Context(), req.FromContact, req.MessageID, req.ToContact)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact    string   `json:"contact"`
		MessageID  string   `json:"message_id"`
		MessageIDs []string `json:"message_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	ids := append([]string(nil), req.MessageIDs...)
	if id := strings.TrimSpace(req.MessageID); id != "" {
		ids = append(ids, id)
	}
	res, err := s.daemon.MarkRead(r.Context(), req.Contact, ids)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreatePoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact     string   `json:"contact"`
		Question    string   `json:"question"`
		Options     []string `json:"options"`
		MultiSelect bool     `json:"multi_select"`
		ReplyTo     string   `json:"reply_to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendPoll(r.Context(), req.Contact, req.Question, req.Options, req.MultiSelect, req.ReplyTo)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleVotePoll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact       string   `json:"contact"`
		PollMessageID string   `json:"poll_message_id"`
		Options       []string `json:"options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.VotePoll(r.Context(), req.Contact, req.PollMessageID, req.Options)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatPresence(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		State   string `json:"state"`
		Media   string `json:"media"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendChatPresence(r.Context(), req.Contact, req.State, req.Media)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePresence(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SendPresence(r.Context(), req.State)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleHistoryRequest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Count   int    `json:"count"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.RequestOlderHistory(r.Context(), req.Contact, req.Count)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDownloadMedia(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact       string `json:"contact"`
		MessageID     string `json:"message_id"`
		OutPath       string `json:"out_path"`
		Format        string `json:"format"`
		Force         bool   `json:"force"`
		IncludeBase64 bool   `json:"include_base64"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.DownloadMedia(r.Context(), wa.DownloadOptions{
		Contact:      req.Contact,
		MessageID:    req.MessageID,
		OutPath:      req.OutPath,
		TargetFormat: req.Format,
		Force:        req.Force,
	})
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}

	out := struct {
		wa.DownloadResult
		Base64 string `json:"base64,omitempty"`
	}{
		DownloadResult: res,
	}
	if req.IncludeBase64 {
		if res.Size > maxBase64Bytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"error": fmt.Sprintf("arquivo muito grande para --base64 (%d bytes; limite %d bytes) — leia diretamente em %s", res.Size, maxBase64Bytes, res.Path),
				"path":  res.Path,
			})
			return
		}
		b, rerr := os.ReadFile(res.Path)
		if rerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("ler mídia baixada para base64: %v", rerr)})
			return
		}
		out.Base64 = base64.StdEncoding.EncodeToString(b)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePruneMedia(w http.ResponseWriter, r *http.Request) {
	removed, freed, err := s.daemon.PruneMediaCache()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"removed":     removed,
		"freed_bytes": freed,
	})
}

func (s *Server) handleGroupInfo(w http.ResponseWriter, r *http.Request) {
	group := strings.TrimSpace(r.URL.Query().Get("group"))
	if group == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parâmetro 'group' é obrigatório"})
		return
	}
	info, err := s.daemon.GetGroupInfo(r.Context(), group)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleGroupCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string   `json:"name"`
		Participants []string `json:"participants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	info, err := s.daemon.CreateGroup(r.Context(), req.Name, req.Participants)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleGroupName(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SetGroupName(r.Context(), req.Group, req.Name)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGroupTopic(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
		Topic string `json:"topic"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SetGroupTopic(r.Context(), req.Group, req.Topic)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGroupPhoto(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
		Path  string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SetGroupPhoto(r.Context(), req.Group, req.Path)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGroupParticipants(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group        string   `json:"group"`
		Action       string   `json:"action"`
		Participants []string `json:"participants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.UpdateGroupParticipants(r.Context(), req.Group, req.Action, req.Participants)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"group":        req.Group,
		"action":       req.Action,
		"participants": res,
		"count":        len(res),
	})
}

func (s *Server) handleGroupInviteLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
		Reset bool   `json:"reset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	link, err := s.daemon.GetGroupInviteLink(r.Context(), req.Group, req.Reset)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"link":  link,
		"reset": req.Reset,
	})
}

func (s *Server) handleGroupJoin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Link string `json:"link"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	info, err := s.daemon.JoinGroupWithLink(r.Context(), req.Link)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleGroupLeave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group string `json:"group"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.LeaveGroup(r.Context(), req.Group)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGroupSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Group    string `json:"group"`
		Announce *bool  `json:"announce"`
		Locked   *bool  `json:"locked"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	if req.Announce == nil && req.Locked == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "informe ao menos 'announce' ou 'locked'"})
		return
	}
	var results []wa.ActionResult
	var chatJID, chatName string
	if req.Announce != nil {
		res, err := s.daemon.SetGroupAnnounce(r.Context(), req.Group, *req.Announce)
		if err != nil {
			writeDaemonError(w, err, http.StatusBadRequest)
			return
		}
		chatJID, chatName = res.ChatJID, res.ChatName
		results = append(results, res)
	}
	if req.Locked != nil {
		res, err := s.daemon.SetGroupLocked(r.Context(), req.Group, *req.Locked)
		if err != nil {
			writeDaemonError(w, err, http.StatusBadRequest)
			return
		}
		chatJID, chatName = res.ChatJID, res.ChatName
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"chat_jid":  chatJID,
		"chat_name": chatName,
		"results":   results,
	})
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	contact := strings.TrimSpace(q.Get("contact"))
	if contact == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parâmetro 'contact' é obrigatório"})
		return
	}
	photoOut := strings.TrimSpace(q.Get("photo_out"))
	info, err := s.daemon.GetProfile(r.Context(), contact, photoOut)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleCheckPhones(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Phones []string `json:"phones"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.CheckPhones(r.Context(), req.Phones)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res, "count": len(res)})
}

func (s *Server) handleGetBlocklist(w http.ResponseWriter, r *http.Request) {
	list, err := s.daemon.GetBlocklist(r.Context())
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocked": list, "count": len(list)})
}

func (s *Server) handleUpdateBlocklist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Action  string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.UpdateBlocklist(r.Context(), req.Contact, req.Action)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatArchive(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Archive *bool  `json:"archive"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	archive := true
	if req.Archive != nil {
		archive = *req.Archive
	}
	res, err := s.daemon.ArchiveChat(r.Context(), req.Contact, archive)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatPin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Pin     *bool  `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	pin := true
	if req.Pin != nil {
		pin = *req.Pin
	}
	res, err := s.daemon.PinChat(r.Context(), req.Contact, pin)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatMute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact  string `json:"contact"`
		Duration string `json:"duration"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.MuteChat(r.Context(), req.Contact, req.Duration)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatUnread(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Unread  *bool  `json:"unread"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	unread := true
	if req.Unread != nil {
		unread = *req.Unread
	}
	res, err := s.daemon.MarkChatUnread(r.Context(), req.Contact, unread)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleChatDisappearing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Contact string `json:"contact"`
		Timer   string `json:"timer"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "JSON inválido"})
		return
	}
	res, err := s.daemon.SetDisappearingTimer(r.Context(), req.Contact, req.Timer)
	if err != nil {
		writeDaemonError(w, err, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	contacts, groups, err := s.daemon.SyncMetadata(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"contacts_synced": contacts,
		"groups_synced":   groups,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.daemon.Logout(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeDaemonError(w http.ResponseWriter, err error, defaultStatus int) {
	var amb *localstore.AmbiguousError
	if errors.As(err, &amb) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":      amb.Error(),
			"candidates": amb.Candidates,
		})
		return
	}
	if errors.Is(err, localstore.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, defaultStatus, map[string]any{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func parseInt(raw string, def int) int {
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

func parseSince(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return n
	}
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		loc = time.Local
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t.Unix()
		}
	}
	return 0
}
