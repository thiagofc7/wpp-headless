package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	localstore "github.com/thiagofc7/wpp-headless/internal/store"
	"github.com/thiagofc7/wpp-headless/internal/wa"
)

const (
	defaultRequestTimeout = 60 * time.Second
	mediaRequestTimeout   = 180 * time.Second
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
	loc     *time.Location
}

func NewClient(baseURL, dataDir string) (*Client, error) {
	tokBytes, err := os.ReadFile(filepath.Join(dataDir, "api.token"))
	if err != nil {
		return nil, fmt.Errorf("não consegui ler o token em %s/api.token (o serviço wpp-headless.service está rodando?): %w", dataDir, err)
	}
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		loc = time.Local
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   strings.TrimSpace(string(tokBytes)),
		http:    &http.Client{},
		loc:     loc,
	}, nil
}

func Run(args []string, baseURL, dataDir string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "ajuda" || args[0] == "help" {
		printUsage()
		return 0
	}

	c, err := NewClient(baseURL, dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "erro: %v\n", err)
		return 1
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "status":
		err = c.cmdStatus(rest)
	case "qr":
		err = c.cmdQR(rest)
	case "parear-codigo", "codigo":
		err = c.cmdPairPhone(rest)
	case "chats", "conversas":
		err = c.cmdChats(rest)
	case "ler", "mensagens":
		err = c.cmdRead(rest)
	case "buscar", "pesquisar":
		err = c.cmdSearch(rest)
	case "contatos":
		err = c.cmdContacts(rest)
	case "enviar", "send":
		err = c.cmdSend(rest)
	case "enviar-arquivo", "arquivo":
		err = c.cmdSendFile(rest)
	case "enviar-audio", "audio":
		err = c.cmdSendAudio(rest)
	case "baixar", "download":
		err = c.cmdDownload(rest)
	case "editar":
		err = c.cmdEdit(rest)
	case "apagar", "deletar":
		err = c.cmdDelete(rest)
	case "reagir":
		err = c.cmdReact(rest)
	case "encaminhar":
		err = c.cmdForward(rest)
	case "marcar-lida", "marcar-lido":
		err = c.cmdMarkRead(rest)
	case "enquete", "poll":
		err = c.cmdPoll(rest)
	case "votar":
		err = c.cmdVote(rest)
	case "localizacao", "localização":
		err = c.cmdLocation(rest)
	case "enviar-contato":
		err = c.cmdSendContact(rest)
	case "digitando":
		err = c.cmdTyping(rest)
	case "presenca", "presença":
		err = c.cmdPresence(rest)
	case "historico", "histórico":
		err = c.cmdHistory(rest)
	case "grupo", "grupos":
		err = c.cmdGroup(rest)
	case "perfil":
		err = c.cmdProfile(rest)
	case "verificar":
		err = c.cmdVerify(rest)
	case "bloqueados":
		err = c.cmdBlocklist(rest)
	case "bloquear":
		err = c.cmdBlock(rest)
	case "desbloquear":
		err = c.cmdUnblock(rest)
	case "chat":
		err = c.cmdChat(rest)
	case "sincronizar", "sync":
		err = c.cmdSync(rest)
	case "logout", "desconectar":
		err = c.cmdLogout(rest)
	default:
		fmt.Fprintf(os.Stderr, "comando desconhecido: %s\n\n", cmd)
		printUsage()
		return 2
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "erro: %v\n", err)
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Print(`wpp — cliente headless do WhatsApp em Go (whatsmeow)

Sessão & Leitura:
  wpp status [--json]
  wpp qr [--png ARQUIVO.png] [--aguardar] [--json]
  wpp parear-codigo <TELEFONE> [--json]
  wpp chats [LIMITE] [--buscar TEXTO] [--grupos] [--nao-lidas] [--json]
  wpp ler <CONTATO> [--limite N] [--desde AAAA-MM-DD] [--primeiro] [--json]
  wpp buscar <TEXTO> [--contato CONTATO] [--limite N] [--json]
  wpp contatos [FILTRO] [--limite N] [--json]
  wpp historico <CONTATO> [--limite 50] [--json]
  wpp sincronizar [--json]
  wpp logout --confirmar [--json]

Envio & Mídia:
  wpp enviar <CONTATO> <TEXTO...> [--responder MSG_ID] [--stdin] [--json]
  wpp enviar-arquivo <CONTATO> <CAMINHO> [--legenda TEXTO] [--responder ID] [--documento] [--visualizacao-unica] [--json]
  wpp enviar-audio <CONTATO> <CAMINHO> [--ptt|--sem-ptt] [--responder ID] [--json]
  wpp baixar <MSG_ID> [--contato CONTATO] [--saida CAMINHO] [--formato mp3|wav] [--forcar] [--base64] [--json]

Ações em Mensagens & Presença:
  wpp editar <CONTATO> <MSG_ID> <NOVO_TEXTO...> [--stdin] [--json]
  wpp apagar <CONTATO> <MSG_ID> [--para-mim] [--json]
  wpp reagir <CONTATO> <MSG_ID> <EMOJI|--remover> [--json]
  wpp encaminhar <ORIGEM> <MSG_ID> <DESTINO> [--json]
  wpp marcar-lida <CONTATO> [--msg-id ID] [--json]
  wpp enquete <CONTATO> <PERGUNTA> <OP1> <OP2> [...] [--multipla] [--responder ID] [--json]
  wpp votar <CONTATO> <POLL_MSG_ID> <OP1> [...] [--json]
  wpp localizacao <CONTATO> <LAT> <LON> [--nome "..."] [--endereco "..."] [--responder ID] [--json]
  wpp enviar-contato <CONTATO> <NOME> <TELEFONE> [--responder ID] [--json]
  wpp digitando <CONTATO> [--audio] [--parar] [--json]
  wpp presenca <online|offline> [--json]

Grupos, Perfis, Bloqueios & Chat:
  wpp grupo info <GRUPO> [--json]
  wpp grupo criar <NOME> <P1> [P2...] [--json]
  wpp grupo renomear <GRUPO> <NOVO_NOME...> [--json]
  wpp grupo descricao <GRUPO> <TEXTO...> [--stdin] [--limpar] [--json]
  wpp grupo foto <GRUPO> <IMAGEM|--remover> [--json]
  wpp grupo adicionar|remover|promover|rebaixar <GRUPO> <P1> [P2...] [--json]
  wpp grupo link <GRUPO> [--revogar] [--json]
  wpp grupo entrar <LINK> [--json]
  wpp grupo sair <GRUPO> --confirmar [--json]
  wpp grupo config <GRUPO> [--so-admins-falam true|false] [--so-admins-editam true|false] [--json]
  wpp perfil <CONTATO> [--foto CAMINHO.jpg] [--json]
  wpp verificar <TEL1> [TEL2...] [--json]
  wpp bloqueados [--json]
  wpp bloquear <CONTATO> --confirmar [--json]
  wpp desbloquear <CONTATO> [--json]
  wpp chat arquivar|desarquivar|fixar|desafixar|nao-lida|lida <CONTATO> [--json]
  wpp chat silenciar <CONTATO> <8h|1s|sempre|desativar> [--json]
  wpp chat temporarias <CONTATO> <off|24h|7d|90d> [--json]

Notas:
  • <CONTATO> aceita nome (sem acento/maiúsculas), telefone (com/sem +55 e 9º dígito) ou JID exato.
  • Em ações de escrita, nomes ambíguos são recusados listando os candidatos com JID exato.
  • Todos os comandos aceitam --json para saída estruturada.
`)
}

func (c *Client) do(method, path string, payload any) (int, []byte, error) {
	return c.doWithTimeout(defaultRequestTimeout, method, path, payload)
}

func (c *Client) doWithTimeout(timeout time.Duration, method, path string, payload any) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("não foi possível falar com o daemon em %s (verifique systemctl --user status wpp-headless): %w", c.baseURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (c *Client) cmdStatus(args []string) error {
	asJSON := hasFlag(args, "--json")
	code, data, err := c.do("GET", "/v1/status", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var st wa.Status
	if err := json.Unmarshal(data, &st); err != nil {
		return err
	}
	fmt.Printf("Estado:     %s (conectado=%v, pareado=%v)\n", st.State, st.Connected, st.Paired)
	if st.JID != "" {
		fmt.Printf("Conta:      %s (+%s) %s\n", st.JID, st.Phone, st.PushName)
	}
	fmt.Printf("Uptime:     %ds\n", st.UptimeSec)
	fmt.Printf("Cache:      %d conversas | %d mensagens | %d contatos\n", st.ChatsCount, st.MessagesCount, st.ContactsCount)
	if st.LastEvent != "" {
		fmt.Printf("Último evt: %s (%s)\n", st.LastEvent, c.fmtTime(st.LastEventAt))
	}
	if !st.Paired {
		fmt.Printf("Pareamento: %s (qr_ativo=%v)\n", st.PairState, st.HasActiveQR)
	}
	return nil
}

func (c *Client) cmdQR(args []string) error {
	asJSON := hasFlag(args, "--json")
	wait := hasFlag(args, "--aguardar")
	pngPath := getFlagValue(args, "--png")

	code, data, err := c.do("GET", "/v1/pair/qr", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	var st wa.QRState
	_ = json.Unmarshal(data, &st)

	if st.Paired {
		if asJSON {
			fmt.Println(string(bytes.TrimSpace(data)))
			return nil
		}
		fmt.Printf("Já está pareado (+%s, conectado=%v).\n", st.PhoneNumber, st.Connected)
		return nil
	}

	if st.Code == "" {
		_, _, err = c.do("POST", "/v1/pair/start", nil)
		if err != nil {
			return err
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(400 * time.Millisecond)
			code, data, err = c.do("GET", "/v1/pair/qr", nil)
			if err != nil {
				return err
			}
			_ = json.Unmarshal(data, &st)
			if st.Code != "" || st.Paired {
				break
			}
		}
	}

	if st.Paired {
		fmt.Printf("Pareado com sucesso (+%s)!\n", st.PhoneNumber)
		return nil
	}
	if st.Code == "" {
		return fmt.Errorf("QR ainda não disponível (estado=%s, erro=%s)", st.PairState, st.LastError)
	}

	if pngPath != "" {
		if err := qrcode.WriteFile(st.Code, qrcode.Medium, 512, pngPath); err != nil {
			return fmt.Errorf("gerar PNG do QR: %w", err)
		}
	}
	if asJSON {
		out := map[string]any{
			"paired":     st.Paired,
			"pair_state": st.PairState,
			"code":       st.Code,
			"expires_at": st.ExpiresAt,
		}
		if pngPath != "" {
			out["png"] = pngPath
		}
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
		return nil
	}

	qr, err := qrcode.New(st.Code, qrcode.Low)
	if err != nil {
		return err
	}
	fmt.Println("Escaneie no WhatsApp > Aparelhos conectados > Conectar aparelho:")
	fmt.Print(renderHalfBlockQR(qr))
	if pngPath != "" {
		fmt.Printf("\nPNG salvo em: %s\n", pngPath)
	}
	if st.ExpiresAt > 0 {
		rem := time.Until(time.Unix(st.ExpiresAt, 0)).Round(time.Second)
		if rem > 0 {
			fmt.Printf("Expira em ~%s.\n", rem)
		}
	}

	if wait {
		fmt.Println("Aguardando leitura do QR...")
		deadline := time.Now().Add(180 * time.Second)
		lastCode := st.Code
		for time.Now().Before(deadline) {
			time.Sleep(2 * time.Second)
			_, data, err = c.do("GET", "/v1/pair/qr", nil)
			if err != nil {
				continue
			}
			var cur wa.QRState
			_ = json.Unmarshal(data, &cur)
			if cur.Paired {
				fmt.Printf("Pareado com sucesso! Conta: +%s\n", cur.PhoneNumber)
				return nil
			}
			if cur.Code != "" && cur.Code != lastCode {
				lastCode = cur.Code
				if pngPath != "" {
					_ = qrcode.WriteFile(cur.Code, qrcode.Medium, 512, pngPath)
				}
				if qr2, qerr := qrcode.New(cur.Code, qrcode.Low); qerr == nil {
					fmt.Println("\nQR atualizado:")
					fmt.Print(renderHalfBlockQR(qr2))
				}
			}
		}
		return errors.New("tempo limite aguardando pareamento")
	}
	return nil
}

func (c *Client) cmdPairPhone(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp parear-codigo <TELEFONE> [--json]")
	}
	code, data, err := c.do("POST", "/v1/pair/phone", map[string]string{"phone": pos[0]})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(data, &resp)
	fmt.Printf("Código de pareamento: %s\n", resp.Code)
	fmt.Println("No celular: WhatsApp > Aparelhos conectados > Conectar aparelho > Conectar com número de telefone.")
	return nil
}

func (c *Client) cmdChats(args []string) error {
	asJSON := hasFlag(args, "--json")
	onlyGroups := hasFlag(args, "--grupos")
	onlyUnread := hasAnyFlag(args, "--nao-lidas", "--não-lidas")
	search := getFlagValue(args, "--buscar")
	limit := 30
	if l := getFlagValue(args, "--limite"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	for _, p := range positionalArgs(args) {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			limit = n
		} else if search == "" {
			search = p
		}
	}

	params := url.Values{}
	params.Set("limit", strconv.Itoa(limit))
	if search != "" {
		params.Set("q", search)
	}
	if onlyGroups {
		params.Set("groups", "1")
	}
	if onlyUnread {
		params.Set("unread", "1")
	}

	code, data, err := c.do("GET", "/v1/chats?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Chats []localstore.Chat `json:"chats"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp.Chats) == 0 {
		fmt.Println("Nenhuma conversa encontrada.")
		return nil
	}
	for i, ch := range resp.Chats {
		tag := ""
		if ch.IsGroup {
			tag = " [grupo]"
		}
		unread := ""
		if ch.UnreadCount > 0 {
			unread = fmt.Sprintf(" (%d não lidas)", ch.UnreadCount)
		}
		who := ""
		if ch.LastFromMe {
			who = "Você: "
		}
		preview := truncate(singleLine(ch.LastText), 80)
		fmt.Printf("%2d. %s%s%s — %s\n", i+1, ch.Name, tag, unread, c.fmtTime(ch.LastTS))
		fmt.Printf("    jid: %s", ch.JID)
		if ch.Phone != "" {
			fmt.Printf(" | tel: +%s", ch.Phone)
		}
		fmt.Println()
		if preview != "" {
			fmt.Printf("    %s%s\n", who, preview)
		}
	}
	return nil
}

func (c *Client) cmdRead(args []string) error {
	asJSON := hasFlag(args, "--json")
	first := hasFlag(args, "--primeiro")
	limit := getFlagValue(args, "--limite")
	since := getFlagValue(args, "--desde")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp ler <CONTATO> [--limite N] [--desde AAAA-MM-DD] [--primeiro] [--json]")
	}
	contact := pos[0]
	if limit == "" && len(pos) >= 2 {
		if _, err := strconv.Atoi(pos[1]); err == nil {
			limit = pos[1]
		}
	}

	params := url.Values{}
	params.Set("contact", contact)
	if limit != "" {
		params.Set("limit", limit)
	}
	if since != "" {
		params.Set("since", since)
	}
	if first {
		params.Set("first", "1")
	}

	code, data, err := c.do("GET", "/v1/messages?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Chat     localstore.Candidate `json:"chat"`
		Messages []localstore.Message `json:"messages"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	fmt.Printf("=== %s (%s) ===\n", resp.Chat.Name, resp.Chat.JID)
	if len(resp.Messages) == 0 {
		fmt.Println("(sem mensagens sincronizadas nessa conversa ainda)")
		return nil
	}
	for _, m := range resp.Messages {
		sender := m.SenderName
		if m.FromMe {
			sender = "Você"
		} else if sender == "" {
			sender = resp.Chat.Name
		}
		editedTag := ""
		if m.Edited {
			editedTag = " [editada]"
		}
		fmt.Printf("[%s] %s (id:%s)%s:\n", c.fmtTime(m.Timestamp), sender, m.ID, editedTag)
		if m.QuotedBody != "" {
			fmt.Printf("  > %s\n", truncate(singleLine(m.QuotedBody), 90))
		}
		fmt.Printf("  %s\n", m.Body)
		if m.HasMedia && !m.Revoked {
			fmt.Printf("  %s\n", formatMediaHint(m))
		}
		if m.Transcript != "" {
			fmt.Printf("  [transcrição: %s]\n", m.Transcript)
		}
		if len(m.Reactions) > 0 {
			fmt.Printf("  [reações: %s]\n", formatReactions(m.Reactions))
		}
	}
	return nil
}

func formatMediaHint(m localstore.Message) string {
	mediaLabel := shortMime(m.MediaMime)
	if mediaLabel == "" {
		mediaLabel = m.MsgType
	}
	var extras []string
	if m.IsPTT {
		extras = append(extras, "voz")
	}
	if m.MediaSeconds > 0 {
		extras = append(extras, fmt.Sprintf("%ds", m.MediaSeconds))
	}
	if m.MediaFilename != "" && m.MsgType == "document" {
		extras = append(extras, m.MediaFilename)
	}
	if len(extras) > 0 {
		mediaLabel += " (" + strings.Join(extras, ", ") + ")"
	}
	hint := fmt.Sprintf("[mídia: %s | baixar: wpp baixar %s]", mediaLabel, m.ID)
	if m.MediaPath != "" {
		hint = fmt.Sprintf("[mídia: %s | baixar: wpp baixar %s | cache: %s]", mediaLabel, m.ID, m.MediaPath)
	}
	return hint
}

func shortMime(mimeType string) string {
	mimeType = strings.TrimSpace(mimeType)
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	return mimeType
}

func formatReactions(reactions []localstore.Reaction) string {
	type bucket struct {
		emoji string
		count int
	}
	var order []bucket
	idxByEmoji := map[string]int{}
	for _, r := range reactions {
		if r.Emoji == "" {
			continue
		}
		if idx, ok := idxByEmoji[r.Emoji]; ok {
			order[idx].count++
		} else {
			idxByEmoji[r.Emoji] = len(order)
			order = append(order, bucket{emoji: r.Emoji, count: 1})
		}
	}
	parts := make([]string, 0, len(order))
	for _, b := range order {
		if b.count > 1 {
			parts = append(parts, fmt.Sprintf("%sx%d", b.emoji, b.count))
		} else {
			parts = append(parts, b.emoji)
		}
	}
	return strings.Join(parts, " ")
}

func (c *Client) cmdSearch(args []string) error {
	asJSON := hasFlag(args, "--json")
	contact := getFlagValue(args, "--contato")
	limit := getFlagValue(args, "--limite")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp buscar <TEXTO> [--contato CONTATO] [--limite N] [--json]")
	}
	query := strings.Join(pos, " ")

	params := url.Values{}
	params.Set("q", query)
	if contact != "" {
		params.Set("contact", contact)
	}
	if limit != "" {
		params.Set("limit", limit)
	}

	code, data, err := c.do("GET", "/v1/search?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Messages []localstore.Message `json:"messages"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp.Messages) == 0 {
		fmt.Println("Nenhuma mensagem encontrada.")
		return nil
	}
	for _, m := range resp.Messages {
		who := m.SenderName
		if m.FromMe {
			who = "Você"
		}
		extra := ""
		if m.Edited {
			extra += " [editada]"
		}
		if m.HasMedia && !m.Revoked {
			extra += " [mídia]"
		}
		fmt.Printf("[%s] %s — %s (id:%s)%s:\n  %s\n", c.fmtTime(m.Timestamp), m.ChatName, who, m.ID, extra, truncate(singleLine(m.Body), 140))
	}
	return nil
}

func (c *Client) cmdContacts(args []string) error {
	asJSON := hasFlag(args, "--json")
	limit := getFlagValue(args, "--limite")
	pos := positionalArgs(args)
	query := strings.Join(pos, " ")

	params := url.Values{}
	if query != "" {
		params.Set("q", query)
	}
	if limit != "" {
		params.Set("limit", limit)
	}

	code, data, err := c.do("GET", "/v1/contacts?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Contacts []localstore.Contact `json:"contacts"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp.Contacts) == 0 {
		fmt.Println("Nenhum contato encontrado.")
		return nil
	}
	for _, ct := range resp.Contacts {
		name := localstore.BestContactName(ct)
		if name == "" {
			name = ct.JID
		}
		fmt.Printf("- %s | tel: +%s | jid: %s\n", name, ct.Phone, ct.JID)
	}
	return nil
}

func (c *Client) cmdSend(args []string) error {
	asJSON := hasFlag(args, "--json")
	useStdin := hasFlag(args, "--stdin")
	replyTo := getFlagValue(args, "--responder")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp enviar <CONTATO> <TEXTO...> [--responder MSG_ID] [--stdin] [--json]")
	}
	contact := pos[0]
	var text string
	if useStdin {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = strings.TrimSpace(string(b))
	} else {
		if len(pos) < 2 {
			return errors.New("informe o texto da mensagem ou use --stdin")
		}
		text = strings.Join(pos[1:], " ")
	}
	if text == "" {
		return errors.New("texto vazio")
	}

	code, data, err := c.do("POST", "/v1/send", map[string]string{
		"contact":  contact,
		"text":     text,
		"reply_to": replyTo,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Enviada para %s (%s) — id: %s às %s\n", res.ChatName, res.ChatJID, res.MessageID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdSendFile(args []string) error {
	asJSON := hasFlag(args, "--json")
	caption := getFlagValue(args, "--legenda")
	replyTo := getFlagValue(args, "--responder")
	asDoc := hasFlag(args, "--documento")
	viewOnce := hasAnyFlag(args, "--visualizacao-unica", "--visualização-única")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp enviar-arquivo <CONTATO> <CAMINHO> [--legenda TEXTO] [--responder ID] [--documento] [--visualizacao-unica] [--json]")
	}
	absPath, err := filepath.Abs(pos[1])
	if err != nil {
		return err
	}
	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/send-file", map[string]any{
		"contact":     pos[0],
		"path":        absPath,
		"caption":     caption,
		"reply_to":    replyTo,
		"as_document": asDoc,
		"view_once":   viewOnce,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Arquivo enviado para %s (%s) — id: %s às %s\n", res.ChatName, res.ChatJID, res.MessageID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdSendAudio(args []string) error {
	asJSON := hasFlag(args, "--json")
	replyTo := getFlagValue(args, "--responder")
	ptt := !hasFlag(args, "--sem-ptt")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp enviar-audio <CONTATO> <CAMINHO> [--ptt|--sem-ptt] [--responder ID] [--json]")
	}
	absPath, err := filepath.Abs(pos[1])
	if err != nil {
		return err
	}
	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/send-audio", map[string]any{
		"contact":  pos[0],
		"path":     absPath,
		"ptt":      ptt,
		"reply_to": replyTo,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	kind := "Nota de voz (PTT)"
	if !ptt {
		kind = "Áudio"
	}
	fmt.Printf("%s enviado para %s (%s) — id: %s às %s\n", kind, res.ChatName, res.ChatJID, res.MessageID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdDownload(args []string) error {
	asJSON := hasFlag(args, "--json")
	includeBase64 := hasFlag(args, "--base64")
	force := hasAnyFlag(args, "--forcar", "--forçar")
	contact := getFlagValue(args, "--contato")
	outRaw := firstNonEmpty(getFlagValue(args, "--saida"), getFlagValue(args, "--saída"))
	format := strings.ToLower(strings.TrimSpace(getFlagValue(args, "--formato")))

	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp baixar <MSG_ID> [--contato CONTATO] [--saida CAMINHO] [--formato mp3|wav] [--forcar] [--base64] [--json]")
	}
	if format != "" && format != "mp3" && format != "wav" {
		return fmt.Errorf("formato inválido %q (use: mp3 ou wav)", format)
	}
	outPath, err := resolveAbsPath(outRaw)
	if err != nil {
		return err
	}

	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/media/download", map[string]any{
		"contact":        contact,
		"message_id":     pos[0],
		"out_path":       outPath,
		"format":         format,
		"force":          force,
		"include_base64": includeBase64,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res struct {
		wa.DownloadResult
		Base64 string `json:"base64"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return err
	}
	if includeBase64 {
		fmt.Println(res.Base64)
		return nil
	}
	var flags []string
	if res.Cached {
		flags = append(flags, "cache")
	}
	if res.Converted {
		flags = append(flags, "convertido")
	}
	suffix := ""
	if len(flags) > 0 {
		suffix = " [" + strings.Join(flags, ", ") + "]"
	}
	fmt.Printf("Mídia baixada (%s, %s, %s)%s\n", res.MsgType, shortMime(res.MimeType), humanBytes(res.Size), suffix)
	fmt.Printf("  caminho: %s\n", res.Path)
	if res.ChatJID != "" {
		chatLabel := res.ChatJID
		if res.ChatName != "" {
			chatLabel = fmt.Sprintf("%s (%s)", res.ChatName, res.ChatJID)
		}
		fmt.Printf("  msg_id:  %s | conversa: %s\n", res.MessageID, chatLabel)
	}
	return nil
}

func (c *Client) cmdEdit(args []string) error {
	asJSON := hasFlag(args, "--json")
	useStdin := hasFlag(args, "--stdin")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp editar <CONTATO> <MSG_ID> <NOVO_TEXTO...> [--stdin] [--json]")
	}
	contact := pos[0]
	msgID := pos[1]
	var text string
	if useStdin {
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = strings.TrimSpace(string(b))
	} else {
		if len(pos) < 3 {
			return errors.New("informe o novo texto ou use --stdin")
		}
		text = strings.Join(pos[2:], " ")
	}
	if text == "" {
		return errors.New("novo texto vazio")
	}

	code, data, err := c.do("POST", "/v1/messages/edit", map[string]string{
		"contact":    contact,
		"message_id": msgID,
		"text":       text,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Mensagem %s editada em %s (%s) às %s\n", res.MessageID, res.ChatName, res.ChatJID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdDelete(args []string) error {
	asJSON := hasFlag(args, "--json")
	forMe := hasFlag(args, "--para-mim")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp apagar <CONTATO> <MSG_ID> [--para-mim] [--json]")
	}
	code, data, err := c.do("POST", "/v1/messages/delete", map[string]any{
		"contact":      pos[0],
		"message_id":   pos[1],
		"for_everyone": !forMe,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	if forMe {
		fmt.Printf("Mensagem %s apagada localmente em %s (%s).\n", res.MessageID, res.ChatName, res.ChatJID)
		if res.Detail != "" {
			fmt.Printf("  nota: %s\n", res.Detail)
		}
	} else {
		fmt.Printf("Mensagem %s apagada para todos em %s (%s).\n", res.MessageID, res.ChatName, res.ChatJID)
	}
	return nil
}

func (c *Client) cmdReact(args []string) error {
	asJSON := hasFlag(args, "--json")
	remove := hasFlag(args, "--remover")
	pos := positionalArgs(args)
	if remove {
		if len(pos) < 2 {
			return errors.New("uso: wpp reagir <CONTATO> <MSG_ID> --remover [--json]")
		}
	} else if len(pos) < 3 {
		return errors.New("uso: wpp reagir <CONTATO> <MSG_ID> <EMOJI|--remover> [--json]")
	}
	emoji := ""
	if !remove {
		emoji = pos[2]
	}

	code, data, err := c.do("POST", "/v1/messages/react", map[string]string{
		"contact":    pos[0],
		"message_id": pos[1],
		"emoji":      emoji,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	if remove {
		fmt.Printf("Reação removida da mensagem %s em %s (%s).\n", res.MessageID, res.ChatName, res.ChatJID)
	} else {
		fmt.Printf("Reagiu com %s à mensagem %s em %s (%s).\n", emoji, res.MessageID, res.ChatName, res.ChatJID)
	}
	return nil
}

func (c *Client) cmdForward(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	var fromContact, msgID, toContact string
	switch len(pos) {
	case 3:
		fromContact, msgID, toContact = pos[0], pos[1], pos[2]
	case 2:
		msgID, toContact = pos[0], pos[1]
	default:
		return errors.New("uso: wpp encaminhar <ORIGEM> <MSG_ID> <DESTINO> [--json]")
	}

	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/messages/forward", map[string]string{
		"from_contact": fromContact,
		"message_id":   msgID,
		"to_contact":   toContact,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Mensagem encaminhada para %s (%s) — novo id: %s às %s\n", res.ChatName, res.ChatJID, res.MessageID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdMarkRead(args []string) error {
	asJSON := hasFlag(args, "--json")
	rawIDs := getFlagValues(args, "--msg-id")
	var msgIDs []string
	for _, raw := range rawIDs {
		for _, part := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				msgIDs = append(msgIDs, s)
			}
		}
	}
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp marcar-lida <CONTATO> [--msg-id ID] [--json]")
	}

	code, data, err := c.do("POST", "/v1/messages/mark-read", map[string]any{
		"contact":     pos[0],
		"message_ids": msgIDs,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	if res.Detail != "" {
		fmt.Printf("Marcada como lida em %s (%s) — %s\n", res.ChatName, res.ChatJID, res.Detail)
	} else {
		fmt.Printf("Conversa %s (%s) marcada como lida.\n", res.ChatName, res.ChatJID)
	}
	return nil
}

func (c *Client) cmdPoll(args []string) error {
	asJSON := hasFlag(args, "--json")
	multi := hasAnyFlag(args, "--multipla", "--múltipla")
	replyTo := getFlagValue(args, "--responder")
	pos := positionalArgs(args)
	if len(pos) < 4 {
		return errors.New("uso: wpp enquete <CONTATO> <PERGUNTA> <OP1> <OP2> [...] [--multipla] [--responder ID] [--json]")
	}

	code, data, err := c.do("POST", "/v1/polls/create", map[string]any{
		"contact":      pos[0],
		"question":     pos[1],
		"options":      pos[2:],
		"multi_select": multi,
		"reply_to":     replyTo,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Enquete enviada para %s (%s) — id: %s às %s\n", res.ChatName, res.ChatJID, res.MessageID, c.fmtTime(res.Timestamp))
	return nil
}

func (c *Client) cmdVote(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 3 {
		return errors.New("uso: wpp votar <CONTATO> <POLL_MSG_ID> <OP1> [...] [--json]")
	}

	code, data, err := c.do("POST", "/v1/polls/vote", map[string]any{
		"contact":         pos[0],
		"poll_message_id": pos[1],
		"options":         pos[2:],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Voto enviado na enquete %s em %s (%s) — id: %s\n", pos[1], res.ChatName, res.ChatJID, res.MessageID)
	return nil
}

func (c *Client) cmdLocation(args []string) error {
	asJSON := hasFlag(args, "--json")
	name := getFlagValue(args, "--nome")
	address := firstNonEmpty(getFlagValue(args, "--endereco"), getFlagValue(args, "--endereço"))
	replyTo := getFlagValue(args, "--responder")
	pos := positionalArgs(args)
	if len(pos) < 3 {
		return errors.New("uso: wpp localizacao <CONTATO> <LAT> <LON> [--nome \"...\"] [--endereco \"...\"] [--responder ID] [--json]")
	}
	lat, err := strconv.ParseFloat(pos[1], 64)
	if err != nil {
		return fmt.Errorf("latitude inválida %q: %w", pos[1], err)
	}
	lon, err := strconv.ParseFloat(pos[2], 64)
	if err != nil {
		return fmt.Errorf("longitude inválida %q: %w", pos[2], err)
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return errors.New("coordenadas fora do intervalo válido (lat -90..90, lon -180..180)")
	}

	code, data, err := c.do("POST", "/v1/send-location", map[string]any{
		"contact":  pos[0],
		"lat":      lat,
		"lon":      lon,
		"name":     name,
		"address":  address,
		"reply_to": replyTo,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Localização (%.6f, %.6f) enviada para %s (%s) — id: %s\n", lat, lon, res.ChatName, res.ChatJID, res.MessageID)
	return nil
}

func (c *Client) cmdSendContact(args []string) error {
	asJSON := hasFlag(args, "--json")
	replyTo := getFlagValue(args, "--responder")
	pos := positionalArgs(args)
	if len(pos) < 3 {
		return errors.New("uso: wpp enviar-contato <CONTATO> <NOME> <TELEFONE> [--responder ID] [--json]")
	}

	code, data, err := c.do("POST", "/v1/send-contact", map[string]string{
		"contact":   pos[0],
		"full_name": pos[1],
		"phone":     pos[2],
		"reply_to":  replyTo,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.SendResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Cartão de contato (%s) enviado para %s (%s) — id: %s\n", pos[1], res.ChatName, res.ChatJID, res.MessageID)
	return nil
}

func (c *Client) cmdTyping(args []string) error {
	asJSON := hasFlag(args, "--json")
	isAudio := hasFlag(args, "--audio")
	stop := hasFlag(args, "--parar")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp digitando <CONTATO> [--audio] [--parar] [--json]")
	}
	state := "composing"
	if stop {
		state = "paused"
	}
	mediaType := "text"
	if isAudio {
		mediaType = "audio"
	}

	code, data, err := c.do("POST", "/v1/chat-presence", map[string]string{
		"contact": pos[0],
		"state":   state,
		"media":   mediaType,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	label := "digitando"
	if stop {
		label = "pausado"
	} else if isAudio {
		label = "gravando áudio"
	}
	fmt.Printf("Indicador '%s' enviado para %s (%s).\n", label, res.ChatName, res.ChatJID)
	return nil
}

func (c *Client) cmdPresence(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp presenca <online|offline> [--json]")
	}

	code, data, err := c.do("POST", "/v1/presence", map[string]string{
		"state": pos[0],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Presença atualizada: %s.\n", firstNonEmpty(res.Detail, res.Action, pos[0]))
	return nil
}

func (c *Client) cmdHistory(args []string) error {
	asJSON := hasFlag(args, "--json")
	count := 50
	if l := getFlagValue(args, "--limite"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n <= 0 {
			return fmt.Errorf("limite inválido %q", l)
		}
		count = n
	}
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp historico <CONTATO> [--limite 50] [--json]")
	}
	if len(pos) >= 2 && getFlagValue(args, "--limite") == "" {
		if n, err := strconv.Atoi(pos[1]); err == nil && n > 0 {
			count = n
		}
	}

	code, data, err := c.do("POST", "/v1/history/request", map[string]any{
		"contact": pos[0],
		"count":   count,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.HistoryRequestResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Pedido de histórico enviado para %s (%s): %d mensagens anteriores a %s (%s).\n",
		res.ChatName, res.ChatJID, res.RequestedCount, res.AnchorMessageID, c.fmtTime(res.AnchorTimestamp))
	if res.Note != "" {
		fmt.Printf("  %s\n", res.Note)
	}
	return nil
}

func (c *Client) cmdGroup(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printGroupUsage()
		return nil
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "info":
		return c.cmdGroupInfo(rest)
	case "criar", "create":
		return c.cmdGroupCreate(rest)
	case "renomear", "nome":
		return c.cmdGroupRename(rest)
	case "descricao", "descrição", "topic":
		return c.cmdGroupTopic(rest)
	case "foto", "photo":
		return c.cmdGroupPhoto(rest)
	case "adicionar", "add":
		return c.cmdGroupParticipants("add", rest)
	case "remover", "remove":
		return c.cmdGroupParticipants("remove", rest)
	case "promover", "promote":
		return c.cmdGroupParticipants("promote", rest)
	case "rebaixar", "demote":
		return c.cmdGroupParticipants("demote", rest)
	case "link":
		return c.cmdGroupLink(rest)
	case "entrar", "join":
		return c.cmdGroupJoin(rest)
	case "sair", "leave":
		return c.cmdGroupLeave(rest)
	case "config", "configurar":
		return c.cmdGroupConfig(rest)
	default:
		return fmt.Errorf("subcomando de grupo desconhecido: %s (rode 'wpp grupo --help')", sub)
	}
}

func printGroupUsage() {
	fmt.Print(`Uso de 'wpp grupo':
  wpp grupo info <GRUPO> [--json]
  wpp grupo criar <NOME> <P1> [P2...] [--json]
  wpp grupo renomear <GRUPO> <NOVO_NOME...> [--json]
  wpp grupo descricao <GRUPO> <TEXTO...> [--stdin] [--limpar] [--json]
  wpp grupo foto <GRUPO> <IMAGEM|--remover> [--json]
  wpp grupo adicionar|remover|promover|rebaixar <GRUPO> <P1> [P2...] [--json]
  wpp grupo link <GRUPO> [--revogar] [--json]
  wpp grupo entrar <LINK> [--json]
  wpp grupo sair <GRUPO> --confirmar [--json]
  wpp grupo config <GRUPO> [--so-admins-falam true|false] [--so-admins-editam true|false] [--json]
`)
}

func (c *Client) cmdGroupInfo(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo info <GRUPO> [--json]")
	}
	params := url.Values{}
	params.Set("group", pos[0])
	code, data, err := c.do("GET", "/v1/groups/info?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var g wa.GroupDetails
	if err := json.Unmarshal(data, &g); err != nil {
		return err
	}
	c.printGroupDetails(g)
	return nil
}

func (c *Client) printGroupDetails(g wa.GroupDetails) {
	fmt.Printf("Grupo:          %s\n", g.Name)
	fmt.Printf("JID:            %s\n", g.JID)
	if g.Topic != "" {
		fmt.Printf("Descrição:      %s\n", singleLine(g.Topic))
	}
	if g.OwnerJID != "" {
		fmt.Printf("Criador:        %s\n", g.OwnerJID)
	}
	if g.CreatedAt > 0 {
		fmt.Printf("Criado em:      %s\n", c.fmtTime(g.CreatedAt))
	}
	fmt.Printf("Configurações:  só-admins-falam=%v | só-admins-editam=%v", g.IsAnnounce, g.IsLocked)
	if g.IsEphemeral && g.DisappearingTimer > 0 {
		fmt.Printf(" | temporárias=%ds", g.DisappearingTimer)
	}
	fmt.Println()
	fmt.Printf("Participantes:  %d\n", g.ParticipantCount)
	for _, p := range g.Participants {
		role := ""
		if p.IsSuperAdmin {
			role = " [superadmin]"
		} else if p.IsAdmin {
			role = " [admin]"
		}
		name := firstNonEmpty(p.Name, p.Phone, p.JID)
		line := fmt.Sprintf("  - %s%s | jid: %s", name, role, p.JID)
		if p.Phone != "" {
			line += " | tel: +" + p.Phone
		}
		fmt.Println(line)
	}
}

func (c *Client) cmdGroupCreate(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp grupo criar <NOME> <P1> [P2...] [--json]")
	}
	code, data, err := c.do("POST", "/v1/groups/create", map[string]any{
		"name":         pos[0],
		"participants": pos[1:],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var g wa.GroupDetails
	_ = json.Unmarshal(data, &g)
	fmt.Printf("Grupo criado: %s (%s) — %d participante(s).\n", g.Name, g.JID, g.ParticipantCount)
	return nil
}

func (c *Client) cmdGroupRename(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return errors.New("uso: wpp grupo renomear <GRUPO> <NOVO_NOME...> [--json]")
	}
	newName := strings.Join(pos[1:], " ")
	code, data, err := c.do("POST", "/v1/groups/name", map[string]string{
		"group": pos[0],
		"name":  newName,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Grupo renomeado para %q (%s).\n", newName, res.ChatJID)
	return nil
}

func (c *Client) cmdGroupTopic(args []string) error {
	asJSON := hasFlag(args, "--json")
	useStdin := hasFlag(args, "--stdin")
	clearTopic := hasFlag(args, "--limpar")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo descricao <GRUPO> <TEXTO...> [--stdin] [--limpar] [--json]")
	}
	var topic string
	switch {
	case clearTopic:
		topic = ""
	case useStdin:
		b, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		topic = strings.TrimSpace(string(b))
	default:
		if len(pos) < 2 {
			return errors.New("informe o texto da descrição, use --stdin ou --limpar")
		}
		topic = strings.Join(pos[1:], " ")
	}
	code, data, err := c.do("POST", "/v1/groups/topic", map[string]string{
		"group": pos[0],
		"topic": topic,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	if topic == "" {
		fmt.Printf("Descrição removida do grupo %s (%s).\n", res.ChatName, res.ChatJID)
	} else {
		fmt.Printf("Descrição atualizada no grupo %s (%s).\n", res.ChatName, res.ChatJID)
	}
	return nil
}

func (c *Client) cmdGroupPhoto(args []string) error {
	asJSON := hasFlag(args, "--json")
	remove := hasFlag(args, "--remover")
	pos := positionalArgs(args)
	if remove {
		if len(pos) < 1 {
			return errors.New("uso: wpp grupo foto <GRUPO> --remover [--json]")
		}
	} else if len(pos) < 2 {
		return errors.New("uso: wpp grupo foto <GRUPO> <IMAGEM|--remover> [--json]")
	}
	var imgPath string
	if !remove {
		var err error
		imgPath, err = filepath.Abs(pos[1])
		if err != nil {
			return err
		}
	}
	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/groups/photo", map[string]string{
		"group": pos[0],
		"path":  imgPath,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	if remove {
		fmt.Printf("Foto removida do grupo %s (%s).\n", res.ChatName, res.ChatJID)
	} else {
		fmt.Printf("Foto atualizada no grupo %s (%s).\n", res.ChatName, res.ChatJID)
	}
	return nil
}

func (c *Client) cmdGroupParticipants(action string, args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 2 {
		return fmt.Errorf("uso: wpp grupo %s <GRUPO> <P1> [P2...] [--json]", actionLabelPT(action))
	}
	code, data, err := c.do("POST", "/v1/groups/participants", map[string]any{
		"group":        pos[0],
		"action":       action,
		"participants": pos[1:],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Participants []wa.GroupParticipantInfo `json:"participants"`
	}
	_ = json.Unmarshal(data, &resp)
	fmt.Printf("Ação '%s' concluída (%d participante(s)):\n", actionLabelPT(action), len(resp.Participants))
	for _, p := range resp.Participants {
		status := "ok"
		if p.Error != 0 {
			status = fmt.Sprintf("erro %d", p.Error)
		}
		fmt.Printf("  - %s (%s): %s\n", firstNonEmpty(p.Name, p.Phone, p.JID), p.JID, status)
	}
	return nil
}

func actionLabelPT(action string) string {
	switch action {
	case "add":
		return "adicionar"
	case "remove":
		return "remover"
	case "promote":
		return "promover"
	case "demote":
		return "rebaixar"
	default:
		return action
	}
}

func (c *Client) cmdGroupLink(args []string) error {
	asJSON := hasFlag(args, "--json")
	reset := hasFlag(args, "--revogar")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo link <GRUPO> [--revogar] [--json]")
	}
	code, data, err := c.do("POST", "/v1/groups/invite-link", map[string]any{
		"group": pos[0],
		"reset": reset,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Link  string `json:"link"`
		Reset bool   `json:"reset"`
	}
	_ = json.Unmarshal(data, &resp)
	if resp.Reset {
		fmt.Printf("Link revogado e regenerado: %s\n", resp.Link)
	} else {
		fmt.Println(resp.Link)
	}
	return nil
}

func (c *Client) cmdGroupJoin(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo entrar <LINK> [--json]")
	}
	code, data, err := c.do("POST", "/v1/groups/join", map[string]string{
		"link": pos[0],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var g wa.GroupDetails
	_ = json.Unmarshal(data, &g)
	fmt.Printf("Entrou no grupo: %s (%s) — %d participante(s).\n", g.Name, g.JID, g.ParticipantCount)
	return nil
}

func (c *Client) cmdGroupLeave(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo sair <GRUPO> --confirmar [--json]")
	}
	if !hasFlag(args, "--confirmar") {
		return fmt.Errorf("para sair permanentemente do grupo %q, rode: wpp grupo sair %q --confirmar", pos[0], pos[0])
	}
	code, data, err := c.do("POST", "/v1/groups/leave", map[string]string{
		"group": pos[0],
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Saiu do grupo %s (%s).\n", res.ChatName, res.ChatJID)
	return nil
}

func (c *Client) cmdGroupConfig(args []string) error {
	asJSON := hasFlag(args, "--json")
	announceRaw := getFlagValue(args, "--so-admins-falam")
	lockedRaw := getFlagValue(args, "--so-admins-editam")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp grupo config <GRUPO> [--so-admins-falam true|false] [--so-admins-editam true|false] [--json]")
	}
	if announceRaw == "" && lockedRaw == "" {
		return errors.New("informe ao menos --so-admins-falam true|false ou --so-admins-editam true|false")
	}
	payload := map[string]any{
		"group": pos[0],
	}
	if announceRaw != "" {
		v, err := parseBoolFlag(announceRaw)
		if err != nil {
			return fmt.Errorf("--so-admins-falam inválido (%w)", err)
		}
		payload["announce"] = v
	}
	if lockedRaw != "" {
		v, err := parseBoolFlag(lockedRaw)
		if err != nil {
			return fmt.Errorf("--so-admins-editam inválido (%w)", err)
		}
		payload["locked"] = v
	}
	code, data, err := c.do("POST", "/v1/groups/settings", payload)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		ChatJID  string            `json:"chat_jid"`
		ChatName string            `json:"chat_name"`
		Results  []wa.ActionResult `json:"results"`
	}
	_ = json.Unmarshal(data, &resp)
	fmt.Printf("Configurações atualizadas para %s (%s):\n", resp.ChatName, resp.ChatJID)
	for _, r := range resp.Results {
		fmt.Printf("  - %s: %s\n", r.Action, firstNonEmpty(r.Detail, "ok"))
	}
	return nil
}

func (c *Client) cmdProfile(args []string) error {
	asJSON := hasFlag(args, "--json")
	photoRaw := getFlagValue(args, "--foto")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp perfil <CONTATO> [--foto CAMINHO.jpg] [--json]")
	}
	photoOut, err := resolveAbsPath(photoRaw)
	if err != nil {
		return err
	}

	params := url.Values{}
	params.Set("contact", pos[0])
	if photoOut != "" {
		params.Set("photo_out", photoOut)
	}
	timeout := defaultRequestTimeout
	if photoOut != "" {
		timeout = mediaRequestTimeout
	}
	code, data, err := c.doWithTimeout(timeout, "GET", "/v1/profile?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var p wa.ProfileInfo
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	fmt.Printf("Nome:       %s\n", firstNonEmpty(p.Name, p.JID))
	fmt.Printf("JID:        %s\n", p.JID)
	if p.Phone != "" {
		fmt.Printf("Telefone:   +%s\n", p.Phone)
	}
	if p.LID != "" {
		fmt.Printf("LID:        %s\n", p.LID)
	}
	if p.VerifiedName != "" {
		fmt.Printf("Verificado: %s\n", p.VerifiedName)
	}
	if p.Status != "" {
		fmt.Printf("Recado:     %s\n", p.Status)
	}
	if p.PictureURL != "" {
		fmt.Printf("Foto URL:   %s\n", p.PictureURL)
	}
	if p.PhotoPath != "" {
		fmt.Printf("Foto salva: %s\n", p.PhotoPath)
	}
	return nil
}

func (c *Client) cmdVerify(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp verificar <TEL1> [TEL2...] [--json]")
	}
	code, data, err := c.do("POST", "/v1/check-phones", map[string]any{
		"phones": pos,
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Results []wa.PhoneCheckResult `json:"results"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	for _, r := range resp.Results {
		if r.IsOnWhatsApp {
			extra := ""
			if r.VerifiedName != "" {
				extra = " | verificado: " + r.VerifiedName
			}
			fmt.Printf("[SIM] %s -> jid: %s | tel: +%s%s\n", r.Query, r.JID, r.Phone, extra)
		} else {
			fmt.Printf("[NÃO] %s (não está no WhatsApp)\n", r.Query)
		}
	}
	return nil
}

func (c *Client) cmdBlocklist(args []string) error {
	asJSON := hasFlag(args, "--json")
	code, data, err := c.do("GET", "/v1/blocklist", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Blocked []wa.BlockedContact `json:"blocked"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	if len(resp.Blocked) == 0 {
		fmt.Println("Nenhum contato bloqueado.")
		return nil
	}
	fmt.Printf("Contatos bloqueados (%d):\n", len(resp.Blocked))
	for _, b := range resp.Blocked {
		line := fmt.Sprintf("  - %s | jid: %s", firstNonEmpty(b.Name, b.Phone, b.JID), b.JID)
		if b.Phone != "" {
			line += " | tel: +" + b.Phone
		}
		fmt.Println(line)
	}
	return nil
}

func (c *Client) cmdBlock(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp bloquear <CONTATO> --confirmar [--json]")
	}
	if !hasFlag(args, "--confirmar") {
		return fmt.Errorf("para bloquear %q, confirme com: wpp bloquear %q --confirmar", pos[0], pos[0])
	}
	code, data, err := c.do("POST", "/v1/blocklist", map[string]string{
		"contact": pos[0],
		"action":  "block",
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Contato bloqueado: %s (%s).\n", res.ChatName, res.ChatJID)
	return nil
}

func (c *Client) cmdUnblock(args []string) error {
	asJSON := hasFlag(args, "--json")
	pos := positionalArgs(args)
	if len(pos) < 1 {
		return errors.New("uso: wpp desbloquear <CONTATO> [--json]")
	}
	code, data, err := c.do("POST", "/v1/blocklist", map[string]string{
		"contact": pos[0],
		"action":  "unblock",
	})
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Printf("Contato desbloqueado: %s (%s).\n", res.ChatName, res.ChatJID)
	return nil
}

func (c *Client) cmdChat(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printChatUsage()
		return nil
	}
	sub := args[0]
	rest := args[1:]
	asJSON := hasFlag(rest, "--json")
	pos := positionalArgs(rest)

	var endpoint string
	var payload map[string]any
	var summaryFn func(wa.ActionResult) string

	switch sub {
	case "arquivar":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat arquivar <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/archive"
		payload = map[string]any{"contact": pos[0], "archive": true}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa arquivada: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "desarquivar":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat desarquivar <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/archive"
		payload = map[string]any{"contact": pos[0], "archive": false}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa desarquivada: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "fixar":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat fixar <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/pin"
		payload = map[string]any{"contact": pos[0], "pin": true}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa fixada: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "desafixar":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat desafixar <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/pin"
		payload = map[string]any{"contact": pos[0], "pin": false}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa desafixada: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "nao-lida", "não-lida":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat nao-lida <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/unread"
		payload = map[string]any{"contact": pos[0], "unread": true}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa marcada como não lida: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "lida":
		if len(pos) < 1 {
			return errors.New("uso: wpp chat lida <CONTATO> [--json]")
		}
		endpoint = "/v1/chats/unread"
		payload = map[string]any{"contact": pos[0], "unread": false}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Conversa marcada como lida: %s (%s).", r.ChatName, r.ChatJID)
		}
	case "silenciar":
		if len(pos) < 2 {
			return errors.New("uso: wpp chat silenciar <CONTATO> <8h|1s|sempre|desativar> [--json]")
		}
		endpoint = "/v1/chats/mute"
		payload = map[string]any{"contact": pos[0], "duration": pos[1]}
		summaryFn = func(r wa.ActionResult) string {
			if r.Action == "unmute" {
				return fmt.Sprintf("Silenciamento desativado para %s (%s).", r.ChatName, r.ChatJID)
			}
			return fmt.Sprintf("Conversa silenciada (%s): %s (%s).", firstNonEmpty(r.Detail, pos[1]), r.ChatName, r.ChatJID)
		}
	case "temporarias", "temporárias":
		if len(pos) < 2 {
			return errors.New("uso: wpp chat temporarias <CONTATO> <off|24h|7d|90d> [--json]")
		}
		endpoint = "/v1/chats/disappearing"
		payload = map[string]any{"contact": pos[0], "timer": pos[1]}
		summaryFn = func(r wa.ActionResult) string {
			return fmt.Sprintf("Mensagens temporárias (%s) configuradas para %s (%s).", firstNonEmpty(r.Detail, pos[1]), r.ChatName, r.ChatJID)
		}
	default:
		return fmt.Errorf("subcomando de chat desconhecido: %s (rode 'wpp chat --help')", sub)
	}

	code, data, err := c.do("POST", endpoint, payload)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var res wa.ActionResult
	_ = json.Unmarshal(data, &res)
	fmt.Println(summaryFn(res))
	return nil
}

func printChatUsage() {
	fmt.Print(`Uso de 'wpp chat':
  wpp chat arquivar <CONTATO> [--json]
  wpp chat desarquivar <CONTATO> [--json]
  wpp chat fixar <CONTATO> [--json]
  wpp chat desafixar <CONTATO> [--json]
  wpp chat nao-lida <CONTATO> [--json]
  wpp chat lida <CONTATO> [--json]
  wpp chat silenciar <CONTATO> <8h|1s|sempre|desativar> [--json]
  wpp chat temporarias <CONTATO> <off|24h|7d|90d> [--json]
`)
}

func (c *Client) cmdSync(args []string) error {
	asJSON := hasFlag(args, "--json")
	code, data, err := c.doWithTimeout(mediaRequestTimeout, "POST", "/v1/sync", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	var resp struct {
		Contacts int `json:"contacts_synced"`
		Groups   int `json:"groups_synced"`
	}
	_ = json.Unmarshal(data, &resp)
	fmt.Printf("Sincronizado: %d contatos e %d grupos.\n", resp.Contacts, resp.Groups)
	return nil
}

func (c *Client) cmdLogout(args []string) error {
	asJSON := hasFlag(args, "--json")
	if !hasFlag(args, "--confirmar") {
		return errors.New("para desconectar o aparelho permanentemente, rode: wpp logout --confirmar")
	}
	code, data, err := c.do("POST", "/v1/logout", nil)
	if err != nil {
		return err
	}
	if code != 200 {
		return parseAPIError(code, data)
	}
	if asJSON {
		fmt.Println(string(bytes.TrimSpace(data)))
		return nil
	}
	fmt.Println("Sessão desconectada.")
	return nil
}

func parseAPIError(code int, data []byte) error {
	var body struct {
		Error      string                 `json:"error"`
		Candidates []localstore.Candidate `json:"candidates"`
	}
	if err := json.Unmarshal(data, &body); err == nil && body.Error != "" {
		if len(body.Candidates) > 0 {
			var sb strings.Builder
			hint := "Use o JID ou telefone exato:"
			if body.Candidates[0].Source == "message" {
				hint = "Informe --contato <JID> para desambiguar:"
			}
			sb.WriteString(body.Error + ". " + hint + "\n")
			for _, cand := range body.Candidates {
				sb.WriteString(fmt.Sprintf("  - %s | jid: %s", cand.Name, cand.JID))
				if cand.Phone != "" {
					sb.WriteString(" | tel: +" + cand.Phone)
				}
				sb.WriteString("\n")
			}
			return errors.New(strings.TrimRight(sb.String(), "\n"))
		}
		return errors.New(body.Error)
	}
	return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(data)))
}

func (c *Client) fmtTime(unixTS int64) string {
	if unixTS <= 0 {
		return "-"
	}
	return time.Unix(unixTS, 0).In(c.loc).Format("02/01 15:04")
}

func renderHalfBlockQR(qr *qrcode.QRCode) string {
	bm := qr.Bitmap()
	var sb strings.Builder
	// Margem branca de 1 linha superior/inferior
	for y := 0; y < len(bm); y += 2 {
		for x := 0; x < len(bm[y]); x++ {
			top := bm[y][x]
			bot := false
			if y+1 < len(bm) {
				bot = bm[y+1][x]
			}
			// Terminal geralmente tem fundo escuro: inverte (módulo preto = espaço, branco = cheio)
			switch {
			case !top && !bot:
				sb.WriteRune('█')
			case !top && bot:
				sb.WriteRune('▀')
			case top && !bot:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteRune('\n')
	}
	return sb.String()
}

var valueFlags = map[string]bool{
	"--buscar":           true,
	"--limite":           true,
	"--desde":            true,
	"--contato":          true,
	"--responder":        true,
	"--legenda":          true,
	"--png":              true,
	"--msg-id":           true,
	"--nome":             true,
	"--endereco":         true,
	"--endereço":         true,
	"--saida":            true,
	"--saída":            true,
	"--formato":          true,
	"--foto":             true,
	"--so-admins-falam":  true,
	"--so-admins-editam": true,
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == name {
			return true
		}
	}
	return false
}

func hasAnyFlag(args []string, names ...string) bool {
	for _, n := range names {
		if hasFlag(args, n) {
			return true
		}
	}
	return false
}

func getFlagValue(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return ""
		}
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(args[i], name+"=") {
			return strings.TrimPrefix(args[i], name+"=")
		}
	}
	return ""
}

func getFlagValues(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		if args[i] == name && i+1 < len(args) {
			out = append(out, args[i+1])
			i++
			continue
		}
		if strings.HasPrefix(args[i], name+"=") {
			out = append(out, strings.TrimPrefix(args[i], name+"="))
		}
	}
	return out
}

func positionalArgs(args []string) []string {
	var out []string
	afterDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if afterDash {
			out = append(out, a)
			continue
		}
		if a == "--" {
			afterDash = true
			continue
		}
		if strings.HasPrefix(a, "--") {
			if valueFlags[a] {
				i++
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

func parseBoolFlag(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "sim", "s", "on", "yes":
		return true, nil
	case "false", "0", "nao", "não", "n", "off", "no":
		return false, nil
	default:
		return false, fmt.Errorf("valor %q (use true ou false)", raw)
	}
}

func resolveAbsPath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", nil
	}
	hasTrailingSep := strings.HasSuffix(p, string(os.PathSeparator))
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if hasTrailingSep && !strings.HasSuffix(abs, string(os.PathSeparator)) {
		abs += string(os.PathSeparator)
	}
	return abs, nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
