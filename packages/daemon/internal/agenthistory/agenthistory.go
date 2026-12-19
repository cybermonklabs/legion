// Package agenthistory is the daemon's record of the conversations its agents have had
// (agent_conversations) and that record's mirror in the Envoy listener's Legion agent registry:
// every claim registration recorded as it happens (Recorder), the conversations of earlier releases
// found by their titles (Backfill), and, while the answer loop is configured, every record
// written to the registry (Mirror), beside the project's `answering` heartbeat, which says whether
// the loop runs. The registry is how Envoy and Dispatch learn that a stopped session was a Legion
// agent whose daemon answers for it.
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

// Store is the history table as this package writes and reads it (store.Store).
type Store interface {
	RegisterConversation(ctx context.Context, c store.AgentConversation) (store.AgentConversation, error)
	ScanConversation(ctx context.Context, c store.AgentConversation) (recorded bool, err error)
	AgentConversations(ctx context.Context, project string) ([]store.AgentConversation, error)
}

// Title is the title a Legion agent's session gives itself (packages/pi-legion/src/session-title.ts,
// and the Claude bridge's `/rename`, internal/claudebridge): `Legion <role> · <ISSUE>`, which for a
// root architect, whose issue is its tree, is `Legion architect · <tree>`. The project's
// controller, an agent of no issue, is `Legion controller`.
func Title(role claim.Role, issue string) string {
	if issue == "" {
		return "Legion " + string(role)
	}
	return "Legion " + string(role) + " · " + issue
}

// Recorder records every registration a claim persists (supervise.Deps.Registered) as a
// registered conversation, and hands the row to Mirror when the answer loop is configured.
type Recorder struct {
	Store Store
	// Harness is the harness a role runs on (config.Config.BackendFor): the registering process
	// runs on it.
	Harness func(claim.Role) runtime.Backend
	Now     func() time.Time
	// Mirror is the registry mirror, nil when the daemon has no Envoy listener to write to.
	Mirror *Mirror
	Log    *slog.Logger
}

// Registered records c's registration: an agent of an issue role, or the project's controller,
// the one agent of no issue. A claim of any other role, or with no session, has nothing to record.
// A failed write is logged: the registration it records has already been persisted, and refusing
// it now would leave the agent without the answer its registration is owed.
func (r Recorder) Registered(ctx context.Context, c supervise.Claim) {
	if !recordable(c) {
		return
	}
	now := r.Now().UTC()
	written, err := r.Store.RegisterConversation(ctx, store.AgentConversation{
		Session: c.Session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
		Harness: r.Harness(c.Role), Location: c.SessionFile, StartedAt: now, RecordedAt: now,
	})
	if err != nil {
		r.Log.Error("legion daemon could not record the registered conversation", "claim", c.Token, "session", c.Session, "error", err)
		return
	}
	if r.Mirror != nil {
		r.Mirror.Put(written)
	}
}

// Restore records each of claims, the claims of project the daemon loaded at boot, as a scanned
// conversation of its agent where the table holds none of its session: the daemon's own record of
// the agents it ran before it recorded registrations, so the mirror's boot batch writes the
// registry entry of each. It reads the project's history once and writes only the sessions it
// lacks, so a boot after the first writes nothing. A conversation starts when its claim was last
// ready, else now. A session the table holds already keeps its row. A failed read or write is
// logged, as Registered's is: the boot does not wait on the history.
func (r Recorder) Restore(ctx context.Context, project string, claims []supervise.Claim) {
	rows, err := r.Store.AgentConversations(ctx, project)
	if err != nil {
		r.Log.Error("legion daemon could not read its conversation history to restore its claims' sessions", "error", err)
		return
	}
	held := make(map[string]bool, len(rows))
	for _, row := range rows {
		held[row.Session] = true
	}
	now := r.Now().UTC()
	for _, c := range claims {
		if !recordable(c) || held[c.Session] {
			continue
		}
		held[c.Session] = true
		started := now
		if !c.LastReady.IsZero() {
			started = c.LastReady.UTC()
		}
		if _, err := r.Store.ScanConversation(ctx, store.AgentConversation{
			Session: c.Session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
			Harness: r.Harness(c.Role), Location: c.SessionFile, StartedAt: started, RecordedAt: now,
		}); err != nil {
			r.Log.Error("legion daemon could not record the conversation of a claim it loaded", "claim", c.Token, "session", c.Session, "error", err)
		}
	}
}

// recordable says whether c's agent has a conversation to record: an agent of an issue role, or
// the project's controller, the one agent of no issue, with a session.
func recordable(c supervise.Claim) bool {
	return (claim.IsRole(c.Role) || c.Role == claim.RoleController) && c.Session != ""
}
