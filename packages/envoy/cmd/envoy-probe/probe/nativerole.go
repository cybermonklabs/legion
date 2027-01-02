package probe

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

// RoleHeld and RoleNotHeld say whether the session of NativeSessionSetting holds the role of
// NativeRoleSetting at the role service. The probe sends to that role only while it does: a listener that
// serves the role drops what the role's holder sends to it, and answers that the message is delivered.
const (
	RoleHeld    = "held"
	RoleNotHeld = "not_held"
)

// The codes of RoleNotHeld, beside the listener's own words for a role that no session holds now: the session
// is not on the native path, a listener serves the role, another process holds it, or no answer
// said who does.
const (
	RoleOffPath     = "off_path"
	RoleAtListener  = "at_listener"
	RoleHeldByOther = "held_by_other"
	RoleUnanswered  = "unanswered"
)

// GapRole is the code of a gap in the mail of the role of NativeRoleSetting.
const GapRole = "role"

func nativeRoleOf(name string) nativeclient.Role {
	claim, err := contracts.RoleClaimOf(name)
	if err != nil {
		return nativeclient.Role{}
	}
	return nativeclient.Role{Project: cmp.Or(claim.Project, contracts.NoProject), Name: claim.Role}
}

func (p *Probe) holdsNativeRole() bool {
	n := p.native
	n.mu.Lock()
	session := n.session
	n.mu.Unlock()
	if session == nil {
		n.saysRole(RoleOffPath, "the session is not on the native path")
		return false
	}
	ctx, cancel := context.WithTimeout(p.ctx, requestTimeout)
	defer cancel()
	code, detail := p.whoHoldsNativeRole(ctx)
	n.saysRole(code, detail)
	if code == "" {
		return true
	}
	_ = session.Claim(n.role, true)
	return false
}

func (p *Probe) whoHoldsNativeRole(ctx context.Context) (code, detail string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.settings.ListenerURL+roleRoute+p.settings.NativeRole, nil)
	if err != nil {
		return RoleUnanswered, err.Error()
	}
	response, err := p.third.http.Do(request)
	if err != nil {
		return RoleUnanswered, err.Error()
	}
	defer drain(response)
	switch response.StatusCode {
	case http.StatusOK:
		var holding listenerwire.RoleHolder
		if err := json.NewDecoder(response.Body).Decode(&holding); err != nil {
			return RoleUnanswered, fmt.Sprintf("the listener's answer could not be read: %v", err)
		}
		switch {
		case holding.ClaimRevision != 0:
			return RoleAtListener, "a listener serves the role, and would drop a message from its own holder"
		case holding.Holder != p.native.id || holding.ClientInstanceID != p.instance || holding.HandedBack:
			return RoleHeldByOther, fmt.Sprintf("the session %s holds the role with the process %q", holding.Holder, holding.ClientInstanceID)
		}
		return "", ""
	case http.StatusNotFound:
		text := answerText(response)
		var refusal listenerwire.RoleRefusal
		_ = json.Unmarshal([]byte(text), &refusal)
		return cmp.Or(printed(string(refusal.Reason)), RoleUnanswered), cmp.Or(refusal.Error, text)
	}
	return RoleUnanswered, fmt.Sprintf("the listener answered %d: %s", response.StatusCode, answerText(response))
}

func (n *nativeSession) saysRole(code, detail string) {
	result := RoleHeld
	if code != "" {
		result = RoleNotHeld
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.over || n.roleSaid == result+code {
		return
	}
	n.roleSaid = result + code
	n.out.write(line{Event: "role", Session: n.id, Role: n.roleName, Result: result, Code: code, Detail: detail, At: new(n.clock.Now())})
	level := slog.LevelInfo
	if code != "" {
		level = slog.LevelWarn
	}
	n.log.Log(context.Background(), level, "envoy-probe: what the probe knows of its role on the native path changed", "role", n.roleName, "result", result, "code", code, "detail", detail)
}

func (m *nativeMail) giveRoleItem(item nativeclient.Item, answer func(nativeclient.Answer) uint64) {
	name := m.n.roleName
	switch {
	case item.Copy != nil:
		m.receives(item.Copy.Body, answer)
		return
	case item.Unreadable != nil:
		m.n.out.write(line{Event: "unreadable", Session: m.n.id, Role: name, MailPath: MailPathNative, ID: item.Unreadable.MessageID, At: new(m.n.clock.Now())})
	default:
		m.saysMissing(line{Code: GapRole, Role: name}, item.Gap, time.Time{})
	}
	answer(nativeclient.Handled)
}
