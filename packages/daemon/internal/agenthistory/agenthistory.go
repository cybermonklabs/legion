package agenthistory

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Store interface {
	RegisterConversation(ctx context.Context, c store.AgentConversation) (store.AgentConversation, error)
	ScanConversations(ctx context.Context, cs []store.AgentConversation) (recorded int, err error)
	AgentConversations(ctx context.Context, project string) ([]store.AgentConversation, error)
	HeldSessions(ctx context.Context, project string) ([]store.HeldSession, error)
}

// Title names the conversation of an agent of role on issue. A conversation restored from a claim token alone
// can have the name of a place of the pod as its role: its title then says that no role is known.
func Title(role claim.Role, issue string) string {
	if claim.NamesNoRole(claim.Agent(role)) {
		role = "agent"
	}
	if issue == "" {
		return "Legion " + string(role)
	}
	return "Legion " + string(role) + " · " + issue
}

type Recorder struct {
	Store           Store
	Harness         func(claim.Role) runtime.Backend
	HarnessForIssue func(context.Context, string, claim.Role) (runtime.Backend, error)
	Now             func() time.Time
	Mirror          *Mirror
	Log             *slog.Logger
}

func (r Recorder) harnessOf(ctx context.Context, c supervise.Claim, session string) (runtime.Backend, error) {
	if backend := c.SessionRun.Backend; session == c.Session && backend != "" {
		return backend, nil
	}
	if served := c.SessionRun.ServesAs; served != "" {
		return r.Harness(served), nil
	}
	if r.HarnessForIssue != nil {
		return r.HarnessForIssue(ctx, c.Issue, c.Role)
	}
	return r.Harness(c.Role), nil
}

func (r Recorder) Registered(ctx context.Context, c supervise.Claim) {
	if !recordable(c) {
		return
	}
	backend, err := r.harnessOf(ctx, c, c.Session)
	if err != nil {
		r.Log.Error("legion daemon could not determine the backend of the registered conversation", "claim", c.Token, "session", c.Session, "error", err)
		return
	}
	now := r.Now().UTC()
	written, err := r.Store.RegisterConversation(ctx, store.AgentConversation{
		Session: c.Session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
		Harness: backend, Location: c.SessionFile, StartedAt: now, RecordedAt: now,
	})
	if err != nil {
		r.Log.Error("legion daemon could not record the registered conversation", "claim", c.Token, "session", c.Session, "error", err)
		return
	}
	if r.Mirror != nil {
		r.Mirror.Put(written)
	}
}

func (r Recorder) Restore(ctx context.Context, project string, claims []supervise.Claim) {
	rows, err := r.Store.AgentConversations(ctx, project)
	if err != nil {
		if ctx.Err() == nil {
			r.Log.Error("legion daemon could not read its conversation history to restore its claims' sessions", "error", err)
		}
		return
	}
	held, err := r.Store.HeldSessions(ctx, project)
	if err != nil && ctx.Err() == nil {
		r.Log.Error("legion daemon could not read the sessions its claims recorded to restore them", "error", err)
	}
	started := make(map[string]time.Time, len(rows))
	registeredToken := map[claim.Token]bool{}
	for _, row := range rows {
		started[row.Session] = row.StartedAt
		if row.Source == store.ConversationRegistered {
			registeredToken[row.Token] = true
		}
	}
	heldOf := make(map[string]store.HeldSession, len(held))
	for _, h := range held {
		heldOf[h.Session] = h
	}
	now := r.Now().UTC()
	var restored []store.AgentConversation
	restore := func(c supervise.Claim, session, file string, at time.Time) {
		if !agentRole(c.Role) {
			return
		}
		if _, recorded := started[session]; recorded {
			return
		}
		backend, err := r.harnessOf(ctx, c, session)
		if err != nil {
			r.Log.Error("legion daemon could not determine the backend of a conversation it was restoring", "claim", c.Token, "session", session, "error", err)
			return
		}
		started[session] = at
		// A session the daemon's own records name must not rank below a registered session of its
		// token in the mirror, as a scanned row would.
		source := store.ConversationScanned
		if registeredToken[c.Token] {
			source = store.ConversationRegistered
		}
		restored = append(restored, store.AgentConversation{
			Session: session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
			Harness: backend, Location: file, StartedAt: at, Source: source, RecordedAt: now, StartEstimated: true,
		})
	}
	heldElsewhere := func(c supervise.Claim, session string) bool {
		h, ok := heldOf[session]
		return ok && h.Claim != c.Token
	}
	loaded := make(map[claim.Token]supervise.Claim, len(claims))
	for _, c := range claims {
		if _, ok := loaded[c.Token]; !ok {
			loaded[c.Token] = c
		}
		if c.Session != "" && !heldElsewhere(c, c.Session) {
			at := now
			if !c.LastReady.IsZero() {
				at = c.LastReady.UTC()
			}
			restore(c, c.Session, c.SessionFile, at)
		}
	}
	before := func(c supervise.Claim) time.Time {
		if at, ok := started[c.Session]; ok && c.Session != "" {
			return at.Add(-time.Millisecond)
		}
		return now
	}
	for _, c := range claims {
		a := c.Abandoned
		if a.Session == "" || heldElsewhere(c, a.Session) {
			continue
		}
		at := before(c)
		if !a.At.IsZero() {
			at = earliest(at, a.At)
		}
		if h, ok := heldOf[a.Session]; ok {
			at = earliest(at, h.RecordedAt)
		}
		restore(c, a.Session, a.SessionFile, at.UTC())
	}
	for _, h := range held {
		c, ok := loaded[h.Claim]
		if !ok {
			c, ok = claimOfToken(project, h.Claim)
		}
		if ok {
			restore(c, h.Session, "", earliest(before(c), h.RecordedAt).UTC())
		}
	}
	if len(restored) == 0 {
		return
	}
	if _, err := r.Store.ScanConversations(ctx, restored); err != nil && ctx.Err() == nil {
		r.Log.Error("legion daemon could not record the sessions of the claims it loaded", "sessions", len(restored), "error", err)
	}
}

func claimOfToken(project string, token claim.Token) (supervise.Claim, bool) {
	if token.IsController() {
		return supervise.Claim{Token: token, Project: project, Role: claim.RoleController}, true
	}
	issue, cut := token.IssueKey()
	agent, slotted := token.Slot()
	if !cut || !slotted {
		return supervise.Claim{}, false
	}
	role := claim.Role(agent)
	if numbered, ok := claim.NumberedAgentRole(string(agent), claim.Roles); ok {
		role = numbered
	}
	return supervise.Claim{Token: token, Project: project, Issue: issue, Role: role}, true
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func recordable(c supervise.Claim) bool {
	return agentRole(c.Role) && c.Session != ""
}

func agentRole(role claim.Role) bool {
	return claim.IsRole(role) || role == claim.RoleController
}
