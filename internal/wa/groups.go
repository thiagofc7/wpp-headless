package wa

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	localstore "github.com/thiagofc7/wpp-headless/internal/store"
)

type GroupParticipantInfo struct {
	JID          string `json:"jid"`
	Phone        string `json:"phone,omitempty"`
	LID          string `json:"lid,omitempty"`
	Name         string `json:"name,omitempty"`
	IsAdmin      bool   `json:"is_admin,omitempty"`
	IsSuperAdmin bool   `json:"is_super_admin,omitempty"`
	Error        int    `json:"error,omitempty"`
}

type GroupDetails struct {
	JID               string                 `json:"jid"`
	Name              string                 `json:"name"`
	Topic             string                 `json:"topic,omitempty"`
	TopicID           string                 `json:"topic_id,omitempty"`
	OwnerJID          string                 `json:"owner_jid,omitempty"`
	CreatedAt         int64                  `json:"created_at,omitempty"`
	IsAnnounce        bool                   `json:"is_announce"`
	IsLocked          bool                   `json:"is_locked"`
	IsEphemeral       bool                   `json:"is_ephemeral"`
	DisappearingTimer uint32                 `json:"disappearing_timer,omitempty"`
	ParticipantCount  int                    `json:"participant_count"`
	Participants      []GroupParticipantInfo `json:"participants"`
}

type ProfileInfo struct {
	JID          string `json:"jid"`
	Phone        string `json:"phone,omitempty"`
	LID          string `json:"lid,omitempty"`
	Name         string `json:"name,omitempty"`
	VerifiedName string `json:"verified_name,omitempty"`
	Status       string `json:"status,omitempty"`
	PictureID    string `json:"picture_id,omitempty"`
	PictureURL   string `json:"picture_url,omitempty"`
	PhotoPath    string `json:"photo_path,omitempty"`
	IsGroup      bool   `json:"is_group,omitempty"`
}

type PhoneCheckResult struct {
	Query        string `json:"query"`
	Normalized   string `json:"normalized,omitempty"`
	IsOnWhatsApp bool   `json:"is_on_whatsapp"`
	JID          string `json:"jid,omitempty"`
	Phone        string `json:"phone,omitempty"`
	VerifiedName string `json:"verified_name,omitempty"`
}

type BlockedContact struct {
	JID   string `json:"jid"`
	LID   string `json:"lid,omitempty"`
	Phone string `json:"phone,omitempty"`
	Name  string `json:"name,omitempty"`
}

func (d *Daemon) resolveGroupTarget(ctx context.Context, groupQuery string) (localstore.Candidate, types.JID, error) {
	target, err := d.ResolveTarget(ctx, groupQuery, true)
	if err != nil {
		return localstore.Candidate{}, types.EmptyJID, err
	}
	jid, err := types.ParseJID(target.JID)
	if err != nil {
		return localstore.Candidate{}, types.EmptyJID, fmt.Errorf("JID de grupo inválido %q: %w", target.JID, err)
	}
	if jid.Server != types.GroupServer {
		return localstore.Candidate{}, types.EmptyJID, fmt.Errorf("o alvo %q (%s) não é um grupo", groupQuery, target.JID)
	}
	return target, jid, nil
}

func (d *Daemon) resolveUserJIDs(ctx context.Context, queries []string) ([]types.JID, error) {
	var out []types.JID
	seen := map[string]bool{}
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		cand, err := d.ResolveTarget(ctx, q, true)
		if err != nil {
			return nil, err
		}
		jid, err := types.ParseJID(cand.JID)
		if err != nil {
			return nil, fmt.Errorf("JID inválido para %q: %w", q, err)
		}
		if jid.Server == types.GroupServer {
			return nil, fmt.Errorf("participante %q é um grupo, não um contato", q)
		}
		key := jid.ToNonAD().String()
		if !seen[key] {
			seen[key] = true
			out = append(out, jid.ToNonAD())
		}
	}
	return out, nil
}

func (d *Daemon) formatGroupDetails(ctx context.Context, info *types.GroupInfo) GroupDetails {
	if info == nil {
		return GroupDetails{}
	}
	owner := ""
	if !info.OwnerPN.IsEmpty() {
		owner = info.OwnerPN.ToNonAD().String()
	} else if !info.OwnerJID.IsEmpty() {
		owner, _ = d.canonicalizeJID(ctx, info.OwnerJID, types.EmptyJID)
	}
	created := int64(0)
	if !info.GroupCreated.IsZero() {
		created = info.GroupCreated.Unix()
	}

	participants := make([]GroupParticipantInfo, 0, len(info.Participants))
	for _, p := range info.Participants {
		participants = append(participants, d.formatParticipant(ctx, p))
	}
	count := info.ParticipantCount
	if count == 0 {
		count = len(participants)
	}
	return GroupDetails{
		JID:               info.JID.ToNonAD().String(),
		Name:              info.Name,
		Topic:             info.Topic,
		TopicID:           info.TopicID,
		OwnerJID:          owner,
		CreatedAt:         created,
		IsAnnounce:        info.IsAnnounce,
		IsLocked:          info.IsLocked,
		IsEphemeral:       info.IsEphemeral,
		DisappearingTimer: info.DisappearingTimer,
		ParticipantCount:  count,
		Participants:      participants,
	}
}

func (d *Daemon) formatParticipant(ctx context.Context, p types.GroupParticipant) GroupParticipantInfo {
	alt := p.PhoneNumber
	if alt.IsEmpty() {
		alt = p.LID
	}
	canonJID, lidJID := d.canonicalizeJID(ctx, p.JID, alt)
	if !p.LID.IsEmpty() && lidJID == "" {
		lidJID = p.LID.ToNonAD().String()
	}
	phone := localstore.PhoneFromJID(canonJID)
	if phone == "" && !p.PhoneNumber.IsEmpty() {
		phone = p.PhoneNumber.User
	}
	name := p.DisplayName
	if looked := d.db.LookupDisplayName(canonJID); looked != "" {
		name = looked
	}
	return GroupParticipantInfo{
		JID:          canonJID,
		Phone:        phone,
		LID:          lidJID,
		Name:         name,
		IsAdmin:      p.IsAdmin,
		IsSuperAdmin: p.IsSuperAdmin,
		Error:        p.Error,
	}
}

func (d *Daemon) GetGroupInfo(ctx context.Context, groupQuery string) (GroupDetails, error) {
	if err := d.requireLoggedIn(); err != nil {
		return GroupDetails{}, err
	}
	_, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return GroupDetails{}, err
	}
	info, err := d.cli.GetGroupInfo(ctx, groupJID)
	if err != nil {
		return GroupDetails{}, fmt.Errorf("obter informações do grupo: %w", err)
	}
	_ = d.db.UpsertChat(localstore.Chat{
		JID:     info.JID.ToNonAD().String(),
		Name:    info.Name,
		IsGroup: true,
	})
	return d.formatGroupDetails(ctx, info), nil
}

func (d *Daemon) CreateGroup(ctx context.Context, name string, participantQueries []string) (GroupDetails, error) {
	if err := d.requireLoggedIn(); err != nil {
		return GroupDetails{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return GroupDetails{}, errors.New("nome do grupo é obrigatório")
	}
	if len([]rune(name)) > 100 {
		return GroupDetails{}, errors.New("nome do grupo excede o limite de 100 caracteres do WhatsApp")
	}
	participants, err := d.resolveUserJIDs(ctx, participantQueries)
	if err != nil {
		return GroupDetails{}, err
	}
	if len(participants) == 0 {
		return GroupDetails{}, errors.New("informe pelo menos um participante para criar o grupo")
	}

	info, err := d.cli.CreateGroup(ctx, whatsmeow.ReqCreateGroup{
		Name:         name,
		Participants: participants,
	})
	if err != nil {
		return GroupDetails{}, fmt.Errorf("criar grupo: %w", err)
	}
	_ = d.db.UpsertChat(localstore.Chat{
		JID:     info.JID.ToNonAD().String(),
		Name:    info.Name,
		IsGroup: true,
	})
	return d.formatGroupDetails(ctx, info), nil
}

func (d *Daemon) SetGroupName(ctx context.Context, groupQuery, newName string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return ActionResult{}, errors.New("novo nome do grupo é obrigatório")
	}
	if len([]rune(newName)) > 100 {
		return ActionResult{}, errors.New("nome do grupo excede o limite de 100 caracteres do WhatsApp")
	}
	_, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}
	if err := d.cli.SetGroupName(ctx, groupJID, newName); err != nil {
		return ActionResult{}, fmt.Errorf("alterar nome do grupo: %w", err)
	}
	_ = d.db.UpsertChat(localstore.Chat{
		JID:     groupJID.ToNonAD().String(),
		Name:    newName,
		IsGroup: true,
	})
	return ActionResult{
		OK:       true,
		Action:   "group_set_name",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: newName,
		Detail:   newName,
	}, nil
}

func (d *Daemon) SetGroupTopic(ctx context.Context, groupQuery, topic string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}
	prevTopicID := ""
	if info, gerr := d.cli.GetGroupInfo(ctx, groupJID); gerr == nil && info != nil {
		prevTopicID = info.TopicID
	}
	if err := d.cli.SetGroupTopic(ctx, groupJID, prevTopicID, "", topic); err != nil {
		return ActionResult{}, fmt.Errorf("alterar descrição do grupo: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "group_set_topic",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   topic,
	}, nil
}

func (d *Daemon) SetGroupPhoto(ctx context.Context, groupQuery, imagePath string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}

	var avatar []byte
	imagePath = strings.TrimSpace(imagePath)
	if imagePath != "" {
		raw, rerr := os.ReadFile(imagePath)
		if rerr != nil {
			return ActionResult{}, fmt.Errorf("ler imagem do grupo: %w", rerr)
		}
		if len(raw) == 0 {
			return ActionResult{}, errors.New("arquivo de imagem vazio")
		}
		jpg, jerr := ensureJPEG(raw)
		if jerr != nil {
			return ActionResult{}, fmt.Errorf("converter foto do grupo para JPEG: %w", jerr)
		}
		avatar = jpg
	}

	picID, err := d.cli.SetGroupPhoto(ctx, groupJID, avatar)
	if err != nil {
		return ActionResult{}, fmt.Errorf("atualizar foto do grupo: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "group_set_photo",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   picID,
	}, nil
}

func (d *Daemon) UpdateGroupParticipants(ctx context.Context, groupQuery, action string, participantQueries []string) ([]GroupParticipantInfo, error) {
	if err := d.requireLoggedIn(); err != nil {
		return nil, err
	}
	var change whatsmeow.ParticipantChange
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "add", "adicionar":
		change = whatsmeow.ParticipantChangeAdd
	case "remove", "remover":
		change = whatsmeow.ParticipantChangeRemove
	case "promote", "promover":
		change = whatsmeow.ParticipantChangePromote
	case "demote", "rebaixar":
		change = whatsmeow.ParticipantChangeDemote
	default:
		return nil, fmt.Errorf("ação de participante inválida %q (use add, remove, promote ou demote)", action)
	}

	_, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return nil, err
	}
	jids, err := d.resolveUserJIDs(ctx, participantQueries)
	if err != nil {
		return nil, err
	}
	if len(jids) == 0 {
		return nil, errors.New("informe pelo menos um participante")
	}

	res, err := d.cli.UpdateGroupParticipants(ctx, groupJID, jids, change)
	if err != nil {
		return nil, fmt.Errorf("atualizar participantes do grupo (%s): %w", action, err)
	}
	out := make([]GroupParticipantInfo, 0, len(res))
	for _, p := range res {
		out = append(out, d.formatParticipant(ctx, p))
	}
	return out, nil
}

func (d *Daemon) GetGroupInviteLink(ctx context.Context, groupQuery string, reset bool) (string, error) {
	if err := d.requireLoggedIn(); err != nil {
		return "", err
	}
	_, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return "", err
	}
	link, err := d.cli.GetGroupInviteLink(ctx, groupJID, reset)
	if err != nil {
		return "", fmt.Errorf("obter link de convite do grupo: %w", err)
	}
	return link, nil
}

func (d *Daemon) JoinGroupWithLink(ctx context.Context, linkOrCode string) (GroupDetails, error) {
	if err := d.requireLoggedIn(); err != nil {
		return GroupDetails{}, err
	}
	code := extractInviteCode(linkOrCode)
	if code == "" {
		return GroupDetails{}, errors.New("link ou código de convite inválido")
	}
	groupJID, err := d.cli.JoinGroupWithLink(ctx, code)
	if err != nil {
		return GroupDetails{}, fmt.Errorf("entrar no grupo via link: %w", err)
	}
	if info, gerr := d.cli.GetGroupInfo(ctx, groupJID); gerr == nil && info != nil {
		_ = d.db.UpsertChat(localstore.Chat{
			JID:     info.JID.ToNonAD().String(),
			Name:    info.Name,
			IsGroup: true,
		})
		return d.formatGroupDetails(ctx, info), nil
	}
	return GroupDetails{JID: groupJID.ToNonAD().String()}, nil
}

func (d *Daemon) LeaveGroup(ctx context.Context, groupQuery string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}
	if err := d.cli.LeaveGroup(ctx, groupJID); err != nil {
		return ActionResult{}, fmt.Errorf("sair do grupo: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "group_leave",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: target.Name,
	}, nil
}

func (d *Daemon) SetGroupAnnounce(ctx context.Context, groupQuery string, announce bool) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}
	if err := d.cli.SetGroupAnnounce(ctx, groupJID, announce); err != nil {
		return ActionResult{}, fmt.Errorf("alterar permissão de envio do grupo: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "group_set_announce",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   fmt.Sprintf("so_admins_falam=%v", announce),
	}, nil
}

func (d *Daemon) SetGroupLocked(ctx context.Context, groupQuery string, locked bool) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	target, groupJID, err := d.resolveGroupTarget(ctx, groupQuery)
	if err != nil {
		return ActionResult{}, err
	}
	if err := d.cli.SetGroupLocked(ctx, groupJID, locked); err != nil {
		return ActionResult{}, fmt.Errorf("alterar permissão de edição do grupo: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "group_set_locked",
		ChatJID:  groupJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   fmt.Sprintf("so_admins_editam=%v", locked),
	}, nil
}

func (d *Daemon) GetProfile(ctx context.Context, contactQuery, photoOutPath string) (ProfileInfo, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ProfileInfo{}, err
	}
	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ProfileInfo{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ProfileInfo{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}

	prof := ProfileInfo{
		JID:     targetJID.ToNonAD().String(),
		Phone:   localstore.PhoneFromJID(targetJID.ToNonAD().String()),
		Name:    target.Name,
		IsGroup: targetJID.Server == types.GroupServer,
	}

	if !prof.IsGroup {
		if users, uerr := d.cli.GetUserInfo(ctx, []types.JID{targetJID}); uerr == nil {
			if info, ok := users[targetJID]; ok {
				prof.Status = info.Status
				prof.PictureID = info.PictureID
				if !info.LID.IsEmpty() {
					prof.LID = info.LID.ToNonAD().String()
				}
				if info.VerifiedName != nil && info.VerifiedName.Details != nil {
					prof.VerifiedName = info.VerifiedName.Details.GetVerifiedName()
				}
			}
		}
	}

	pic, picErr := d.cli.GetProfilePictureInfo(ctx, targetJID, &whatsmeow.GetProfilePictureParams{Preview: false})
	if picErr == nil && pic != nil {
		prof.PictureURL = pic.URL
		if pic.ID != "" {
			prof.PictureID = pic.ID
		}
	}

	if outPath := strings.TrimSpace(photoOutPath); outPath != "" {
		if prof.PictureURL == "" {
			if picErr != nil {
				return prof, fmt.Errorf("foto de perfil indisponível: %w", picErr)
			}
			return prof, errors.New("contato não possui foto de perfil visível")
		}
		dest := outPath
		if strings.HasSuffix(outPath, string(os.PathSeparator)) {
			dest = filepath.Join(outPath, targetJID.User+".jpg")
		} else if fi, serr := os.Stat(outPath); serr == nil && fi.IsDir() {
			dest = filepath.Join(outPath, targetJID.User+".jpg")
		}
		if derr := downloadURLAtomic(ctx, prof.PictureURL, dest); derr != nil {
			return prof, fmt.Errorf("baixar foto de perfil: %w", derr)
		}
		prof.PhotoPath = dest
	}

	return prof, nil
}

func (d *Daemon) CheckPhones(ctx context.Context, phones []string) ([]PhoneCheckResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return nil, err
	}
	if len(phones) == 0 {
		return nil, errors.New("informe pelo menos um telefone")
	}

	type queryMeta struct {
		raw        string
		candidates []string
	}
	var metas []queryMeta
	var allProbes []string
	probeSeen := map[string]bool{}

	for _, raw := range phones {
		rawTrim := strings.TrimSpace(raw)
		if rawTrim == "" {
			continue
		}
		digits := localstore.DigitsOnly(rawTrim)
		cands := localstore.NormalizeBRPhoneCandidates(digits)
		if len(cands) == 0 && digits != "" {
			cands = []string{digits}
		}
		metas = append(metas, queryMeta{raw: rawTrim, candidates: cands})
		for _, c := range cands {
			p := "+" + c
			if !probeSeen[p] {
				probeSeen[p] = true
				allProbes = append(allProbes, p)
			}
		}
	}
	if len(allProbes) == 0 {
		return nil, errors.New("nenhum número de telefone válido informado")
	}

	resp, err := d.cli.IsOnWhatsApp(ctx, allProbes)
	if err != nil {
		return nil, fmt.Errorf("verificar números no WhatsApp: %w", err)
	}

	byQuery := map[string]types.IsOnWhatsAppResponse{}
	for _, item := range resp {
		byQuery[item.Query] = item
		if item.Query != "" {
			byQuery[localstore.DigitsOnly(item.Query)] = item
		}
	}

	results := make([]PhoneCheckResult, 0, len(metas))
	for _, m := range metas {
		res := PhoneCheckResult{Query: m.raw}
		if len(m.candidates) > 0 {
			res.Normalized = "+" + m.candidates[0]
		}
		for _, c := range m.candidates {
			item, ok := byQuery["+"+c]
			if !ok {
				item, ok = byQuery[c]
			}
			if ok && item.IsIn {
				res.IsOnWhatsApp = true
				res.Normalized = "+" + c
				res.JID, res.Phone = d.resolveIsOnWhatsAppJID(ctx, item, c)
				if item.VerifiedName != nil && item.VerifiedName.Details != nil {
					res.VerifiedName = item.VerifiedName.Details.GetVerifiedName()
				}
				break
			}
		}
		results = append(results, res)
	}
	return results, nil
}

func (d *Daemon) GetBlocklist(ctx context.Context) ([]BlockedContact, error) {
	if err := d.requireLoggedIn(); err != nil {
		return nil, err
	}
	bl, err := d.cli.GetBlocklist(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("obter lista de bloqueados: %w", err)
	}
	if bl == nil {
		return nil, nil
	}
	out := make([]BlockedContact, 0, len(bl.Items))
	for _, item := range bl.Items {
		primary := item.PN
		alt := item.LID
		if primary.IsEmpty() {
			primary = item.LID
			alt = types.EmptyJID
		}
		if primary.IsEmpty() {
			continue
		}
		canonJID, lidJID := d.canonicalizeJID(ctx, primary, alt)
		if !item.LID.IsEmpty() && lidJID == "" {
			lidJID = item.LID.ToNonAD().String()
		}
		out = append(out, BlockedContact{
			JID:   canonJID,
			LID:   lidJID,
			Phone: localstore.PhoneFromJID(canonJID),
			Name:  d.db.LookupDisplayName(canonJID),
		})
	}
	return out, nil
}

func (d *Daemon) UpdateBlocklist(ctx context.Context, contactQuery, action string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	var act events.BlocklistChangeAction
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "block", "bloquear":
		act = events.BlocklistChangeActionBlock
	case "unblock", "desbloquear":
		act = events.BlocklistChangeActionUnblock
	default:
		return ActionResult{}, fmt.Errorf("ação de bloqueio inválida %q (use 'block' ou 'unblock')", action)
	}

	target, err := d.ResolveTarget(ctx, contactQuery, true)
	if err != nil {
		return ActionResult{}, err
	}
	targetJID, err := types.ParseJID(target.JID)
	if err != nil {
		return ActionResult{}, fmt.Errorf("JID inválido %q: %w", target.JID, err)
	}
	if targetJID.Server == types.GroupServer {
		return ActionResult{}, errors.New("não é possível bloquear um grupo; informe um contato individual")
	}

	if _, err := d.cli.UpdateBlocklist(ctx, targetJID, act, ""); err != nil {
		return ActionResult{}, fmt.Errorf("atualizar lista de bloqueados (%s): %w", action, err)
	}
	return ActionResult{
		OK:       true,
		Action:   string(act),
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
	}, nil
}

func (d *Daemon) ArchiveChat(ctx context.Context, contactQuery string, archive bool) (ActionResult, error) {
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

	lastTS, lastKey := d.latestMessageKey(targetJID)
	patch := appstate.BuildArchive(targetJID, archive, lastTS, lastKey)
	if err := d.cli.SendAppState(ctx, patch); err != nil {
		return ActionResult{}, fmt.Errorf("arquivar/desarquivar conversa: %w", err)
	}
	act := "unarchive"
	if archive {
		act = "archive"
	}
	return ActionResult{
		OK:       true,
		Action:   act,
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
	}, nil
}

func (d *Daemon) PinChat(ctx context.Context, contactQuery string, pin bool) (ActionResult, error) {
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

	patch := appstate.BuildPin(targetJID, pin)
	if err := d.cli.SendAppState(ctx, patch); err != nil {
		return ActionResult{}, fmt.Errorf("fixar/desafixar conversa: %w", err)
	}
	act := "unpin"
	if pin {
		act = "pin"
	}
	return ActionResult{
		OK:       true,
		Action:   act,
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
	}, nil
}

func (d *Daemon) MuteChat(ctx context.Context, contactQuery, duration string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	mute, dur, label, err := parseMuteDuration(duration)
	if err != nil {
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

	patch := appstate.BuildMute(targetJID, mute, dur)
	if err := d.cli.SendAppState(ctx, patch); err != nil {
		return ActionResult{}, fmt.Errorf("silenciar conversa: %w", err)
	}
	act := "unmute"
	if mute {
		act = "mute"
	}
	return ActionResult{
		OK:       true,
		Action:   act,
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   label,
	}, nil
}

func (d *Daemon) MarkChatUnread(ctx context.Context, contactQuery string, unread bool) (ActionResult, error) {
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

	lastTS, lastKey := d.latestMessageKey(targetJID)
	patch := appstate.BuildMarkChatAsRead(targetJID, !unread, lastTS, lastKey)
	if err := d.cli.SendAppState(ctx, patch); err != nil {
		return ActionResult{}, fmt.Errorf("alterar status de leitura da conversa: %w", err)
	}
	if unread {
		_ = d.db.SetChatUnread(targetJID.ToNonAD().String(), 1)
	} else {
		_ = d.db.ClearChatUnread(targetJID.ToNonAD().String())
	}
	act := "mark_chat_read"
	if unread {
		act = "mark_chat_unread"
	}
	return ActionResult{
		OK:       true,
		Action:   act,
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
	}, nil
}

func (d *Daemon) SetDisappearingTimer(ctx context.Context, contactQuery, timer string) (ActionResult, error) {
	if err := d.requireLoggedIn(); err != nil {
		return ActionResult{}, err
	}
	dur, label, err := parseDisappearingTimer(timer)
	if err != nil {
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

	if err := d.cli.SetDisappearingTimer(ctx, targetJID, dur, time.Now()); err != nil {
		return ActionResult{}, fmt.Errorf("configurar mensagens temporárias: %w", err)
	}
	return ActionResult{
		OK:       true,
		Action:   "disappearing_timer",
		ChatJID:  targetJID.ToNonAD().String(),
		ChatName: target.Name,
		Detail:   label,
	}, nil
}

func (d *Daemon) latestMessageKey(chatJID types.JID) (time.Time, *waCommon.MessageKey) {
	msgs, err := d.db.GetMessages(chatJID.ToNonAD().String(), 1, 0)
	if err != nil || len(msgs) == 0 {
		return time.Time{}, nil
	}
	m := msgs[len(msgs)-1]
	if m.ID == "" {
		return time.Time{}, nil
	}
	key := &waCommon.MessageKey{
		RemoteJID: proto.String(chatJID.ToNonAD().String()),
		FromMe:    proto.Bool(m.FromMe),
		ID:        proto.String(m.ID),
	}
	if chatJID.Server == types.GroupServer && !m.FromMe {
		part := m.RawSenderJID
		if part == "" {
			part = m.SenderJID
		}
		if part != "" {
			key.Participant = proto.String(part)
		}
	}
	return time.Unix(m.Timestamp, 0), key
}

func parseMuteDuration(raw string) (mute bool, dur time.Duration, label string, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "desativar", "unmute", "0", "nao", "não", "false":
		return false, 0, "desativado", nil
	case "8h", "8horas", "8hours":
		return true, 8 * time.Hour, "8h", nil
	case "1s", "1w", "7d", "1semana", "semana", "1week":
		return true, 7 * 24 * time.Hour, "1 semana", nil
	case "sempre", "forever", "always", "permanente", "permanent", "indefinido":
		return true, 0, "sempre", nil
	default:
		if parsed, perr := time.ParseDuration(strings.TrimSpace(raw)); perr == nil && parsed > 0 {
			return true, parsed, parsed.String(), nil
		}
		return false, 0, "", fmt.Errorf("duração inválida %q (use: 8h, 1s, sempre ou desativar)", raw)
	}
}

func parseDisappearingTimer(raw string) (time.Duration, string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "0", "desativar", "desativado", "nao", "não":
		return whatsmeow.DisappearingTimerOff, "off", nil
	case "24h", "1d", "24horas", "1dia":
		return whatsmeow.DisappearingTimer24Hours, "24h", nil
	case "7d", "1s", "1w", "7dias", "1semana":
		return whatsmeow.DisappearingTimer7Days, "7d", nil
	case "90d", "90dias", "3m":
		return whatsmeow.DisappearingTimer90Days, "90d", nil
	default:
		if dur, ok := whatsmeow.ParseDisappearingTimerString(strings.TrimSpace(raw)); ok {
			return dur, strings.TrimSpace(raw), nil
		}
		return 0, "", fmt.Errorf("tempo de mensagens temporárias inválido %q (use: off, 24h, 7d ou 90d)", raw)
	}
}

func extractInviteCode(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "?"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, "/")
	for _, prefix := range []string{
		"https://chat.whatsapp.com/invite/",
		"http://chat.whatsapp.com/invite/",
		"https://chat.whatsapp.com/",
		"http://chat.whatsapp.com/",
		"chat.whatsapp.com/invite/",
		"chat.whatsapp.com/",
	} {
		if strings.HasPrefix(strings.ToLower(s), prefix) {
			s = s[len(prefix):]
			break
		}
	}
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSpace(s)
}

func ensureJPEG(data []byte) ([]byte, error) {
	if http.DetectContentType(data) == "image/jpeg" {
		return data, nil
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func downloadURLAtomic(ctx context.Context, urlStr, dstPath string) error {
	parent := filepath.Dir(dstPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d ao baixar foto de perfil", resp.StatusCode)
	}

	tmp, err := os.CreateTemp(parent, ".wpp-avatar-*")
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
	if _, err := io.Copy(tmp, io.LimitReader(resp.Body, 10*1024*1024)); err != nil {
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
