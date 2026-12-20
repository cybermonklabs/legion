// Package agenthistory is the daemon's record of the conversations its agents have had
// (agent_conversations) and that record's mirror in the Envoy listener's Legion agent registry:
// every claim registration recorded as it happens (Recorder), the sessions the daemon's records
// held before it recorded registrations, restored at boot (Recorder.Restore), the conversations of
// earlier releases found by their titles (Backfill), and, whenever the daemon has an `envoy_url`,
// every record written to the registry (Mirror), beside the project's `answering` heartbeat, which
// says whether the loop runs. The registry is how Envoy and Dispatch learn that a stopped session
// was a Legion agent whose daemon answers for it.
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

// Store is the history table as this package writes and reads it, and the sessions the claims
// recorded (store.Store).
type Store interface {
	RegisterConversation(ctx context.Context, c store.AgentConversation) (store.AgentConversation, error)
	ScanConversations(ctx context.Context, cs []store.AgentConversation) (recorded int, err error)
	AgentConversations(ctx context.Context, project string) ([]store.AgentConversation, error)
	HeldSessions(ctx context.Context, project string) ([]store.HeldSession, error)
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

// Recorder records every registration a claim persists (supervise.Deps.Registered), and the
// operator's controller's, as a registered conversation, and hands the row to Mirror whenever the
// daemon has an `envoy_url`.
type Recorder struct {
	Store Store
	// Harness is the harness a role runs on for a claim of issue (internal/daemon's roleBackends),
	// which may read the issue's plan: the registering process runs on it.
	Harness func(ctx context.Context, issue string, role claim.Role) runtime.Backend
	// RoleHarness is the harness the deployment names for role (config.Config.BackendFor), which
	// Restore records: it reads nothing, so the boot's cost does not grow with the project's issues.
	RoleHarness func(claim.Role) runtime.Backend
	// Roles are the deployment's issue roles (config.Config.IssueRoles): a numbered agent's name
	// (implementer-2) is read back to the role it is of among them (claim.NumberedAgentRole).
	Roles []claim.Role
	Now   func() time.Time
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
		Harness: r.Harness(ctx, c.Issue, c.Role), Location: c.SessionFile, StartedAt: now, RecordedAt: now,
	})
	if err != nil {
		r.Log.Error("legion daemon could not record the registered conversation", "claim", c.Token, "session", c.Session, "error", err)
		return
	}
	if r.Mirror != nil {
		r.Mirror.Put(written)
	}
}

// Restore records every session the daemon's records hold for a claim of project, as a scanned
// conversation of the claim's agent where the table holds none of it, so the mirror's boot batch
// writes the registry entry of each: the session each of claims records now and the one it last
// abandoned, claims being every claim of project in any state as the boot loads them
// (store.EveryClaimOfProject) and the project's controller as its controllers row records it; and
// each other session claim_sessions holds for a claim of project (store.HeldSessions), whether or
// not its claim's row is still there: a hold whose claim row an operator deleted is the claim its
// token names (claimOfToken). Those are the agents the daemon ran before it recorded
// registrations, stopped ones included. Only a claim of an issue role or the project's controller
// has its sessions recorded (agentRole). A session a claim records now started when the claim was
// last ready, else now. Any other session of the claim started no later than the earliest record of
// it: when the table took its hold, when the claim abandoned it, and a millisecond, the registry's
// resolution, before the session the claim records now started, so it never reads as its role's
// newest. A session claim_sessions holds for one claim is that claim's, whichever claim records it;
// any other session several claims record is recorded under the claim that records it now, else the
// one that abandoned it. Each is recorded on the harness the deployment names for its role
// (RoleHarness), not the one its issue's plan names, which would cost a read per issue. It reads
// the project's history and its held sessions once each and writes every session the history lacks
// in one statement (store.ScanConversations), so its cost does not grow with the project, and a
// boot after the first writes nothing. A session the table holds already keeps its row. A failed
// read or write is logged, as Registered's is: a failure does not stop the boot, and a failed read
// of the held sessions leaves the claims' own sessions to restore.
func (r Recorder) Restore(ctx context.Context, project string, claims []supervise.Claim) {
	rows, err := r.Store.AgentConversations(ctx, project)
	if err != nil {
		r.Log.Error("legion daemon could not read its conversation history to restore its claims' sessions", "error", err)
		return
	}
	held, err := r.Store.HeldSessions(ctx, project)
	if err != nil {
		r.Log.Error("legion daemon could not read the sessions its claims recorded to restore them", "error", err)
	}
	started := make(map[string]time.Time, len(rows))
	for _, row := range rows {
		started[row.Session] = row.StartedAt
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
		started[session] = at
		restored = append(restored, store.AgentConversation{
			Session: session, Project: c.Project, Issue: c.Issue, Role: c.Role, Token: c.Token,
			Harness: r.RoleHarness(c.Role), Location: file, StartedAt: at, RecordedAt: now,
		})
	}
	// heldElsewhere says whether claim_sessions holds session for another claim than c's.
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
	// before is the latest an earlier session of c can have started at.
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
			c, ok = claimOfToken(project, h.Claim, r.Roles)
		}
		if ok {
			restore(c, h.Session, "", earliest(before(c), h.RecordedAt).UTC())
		}
	}
	if len(restored) == 0 {
		return
	}
	if _, err := r.Store.ScanConversations(ctx, restored); err != nil {
		r.Log.Error("legion daemon could not record the sessions of the claims it loaded", "sessions", len(restored), "error", err)
	}
}

// claimOfToken is the claim token names, read from the token alone, for a hold whose claim row is
// gone (an operator deletes one by hand): the project's controller, or the agent of the issue its
// token names, whose role is the one a numbered agent's name is of among roles, the deployment's
// issue roles, else the agent's own name. A token of neither shape names none.
func claimOfToken(project string, token claim.Token, roles []claim.Role) (supervise.Claim, bool) {
	if token.IsController() {
		return supervise.Claim{Token: token, Project: project, Role: claim.RoleController}, true
	}
	issue, cut := token.IssueKey()
	agent, slotted := token.Slot()
	if !cut || !slotted {
		return supervise.Claim{}, false
	}
	role := claim.Role(agent)
	if numbered, ok := claim.NumberedAgentRole(string(agent), roles); ok {
		role = numbered
	}
	return supervise.Claim{Token: token, Project: project, Issue: issue, Role: role}, true
}

// earliest is the earlier of a and b.
func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// recordable says whether c's agent has a conversation to record: an agent of an issue role, or
// the project's controller, the one agent of no issue, with a session.
func recordable(c supervise.Claim) bool {
	return agentRole(c.Role) && c.Session != ""
}

// agentRole says whether a claim of role runs an agent whose conversations are recorded: an issue
// role's, or the project's controller, the one agent of no issue.
func agentRole(role claim.Role) bool {
	return claim.IsRole(role) || role == claim.RoleController
}
