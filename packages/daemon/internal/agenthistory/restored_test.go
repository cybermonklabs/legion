package agenthistory

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// productionClaims is the size of the largest project at the time of writing: its daemon booted
// with 7,508 claims on 2026-11-16 (store's TestTheBootHoldsAProjectOfProductionSizeInAFewStatements).
const productionClaims = 7508

// ompHarness puts every role of every issue on Oh My Pi (Recorder.Harness).
func ompHarness(context.Context, string, claim.Role) runtime.Backend { return runtime.BackendOmp }

// roleHarness is a deployment that puts the reviewer on Claude Code and every other role on Oh My
// Pi (Recorder.RoleHarness).
func roleHarness(role claim.Role) runtime.Backend {
	if role == claim.RoleReviewer {
		return runtime.BackendClaude
	}
	return runtime.BackendOmp
}

// The boot restores the history inside the 30 s budget the boot's other steps share
// (internal/daemon's bootTimeout), so its cost must not grow with the project's sessions: over a
// project of production size, 7,508 claims, half of them with an abandoned session, which is 11,262
// sessions the history lacks, Restore records every one well inside a third of that budget while
// each round trip to the database is held back by a millisecond, the network between a daemon and a
// Postgres that is not on its machine (testdb.Delayed). A restore that wrote a session at a time
// would take 11,262 transactions, past the budget.
func TestTheBootRestoresAProjectOfProductionSizeWellInsideItsBudget(t *testing.T) {
	t.Parallel()
	const timeBound = 10 * time.Second
	ctx := context.Background()
	pooled := testpg.Clone(t, "legion_agenthistory_test")
	seeded, err := store.Open(ctx, pooled)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seeded.Close)
	if _, err := seeded.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak,
		abandoned_session)
		select 'legion-sjawharlegion-legion-' || n || '-implementer', 'sjawharlegion', 'LEGION-' || n, 'LEGION-' || n, 'implementer', 1,
			s, '/state/sessions/--w--/2026-11-16T00-00-00-000Z_' || s || '.jsonl', 'queued', '', 0, 0, 0, 0,
			case when n % 2 = 0 then jsonb_build_object('session', a,
				'sessionFile', '/state/sessions/--w--/2026-11-15T00-00-00-000Z_' || a || '.jsonl',
				'why', 'a retry asked for a new session', 'at', '2026-11-16T00:00:00Z') end
		from (select n, gen_random_uuid()::text as s, gen_random_uuid()::text as a
			from generate_series(1, $1::int) as n) as seeded`, productionClaims); err != nil {
		t.Fatalf("record %d claims: %v", productionClaims, err)
	}
	claims, err := seeded.EveryClaimOfProject(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	delayed, err := store.Open(ctx, testdb.Delayed(t, pooled, time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delayed.Close)
	recorder := Recorder{Store: delayed, RoleHarness: roleHarness,
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	boot, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	recorder.Restore(boot, legionProject, claims)
	took := time.Since(started)
	var restored int
	if err := seeded.Pool().QueryRow(ctx, `select count(*) from agent_conversations where project = $1`, legionProject).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	want := productionClaims + productionClaims/2
	t.Logf("%d claims, %d sessions, a millisecond a round trip: restored %d in %v", productionClaims, want, restored, took)
	if restored != want || took > timeBound {
		t.Fatalf("the restore recorded %d of %d sessions in %v; want every one within %v", restored, want, took, timeBound)
	}
}

// scanCounter is the store, counting the conversations Restore asks it to scan.
type scanCounter struct {
	*store.Store
	scans int
}

func (s *scanCounter) ScanConversations(ctx context.Context, cs []store.AgentConversation) (int, error) {
	s.scans += len(cs)
	return s.Store.ScanConversations(ctx, cs)
}

// A claim the daemon loads at boot with a recorded session is the daemon's own record of an agent
// it ran, before it recorded registrations among them: Recorder.Restore records it as a scanned
// conversation of that agent where the table holds none of the session, started when the claim was
// last ready, so the mirror's boot batch writes its registry entry. The controls, each read from
// the scans Restore asks of the store, since the store's own insert keeps a row it holds: a session
// the table already holds as a registration keeps the row its registration wrote, a claim with no
// session records nothing, and a second restore of the same claims writes nothing more.
func TestTheRecorderRestoresTheSessionOfALoadedClaimTheTableLacks(t *testing.T) {
	st, _ := migratedStore(t)
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	counted := &scanCounter{Store: st}
	recorder := Recorder{Store: counted, RoleHarness: roleHarness,
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	ctx := context.Background()

	reviewer := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Session: "ses-reviewer", SessionFile: "/sessions/ses-reviewer.jsonl", LastReady: ready}
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController,
		Session: "ses-controller", SessionFile: "/sessions/ses-controller.jsonl"}
	again := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Session: registered.Session, SessionFile: "/elsewhere.jsonl", LastReady: ready}
	unregistered := supervise.Claim{Token: token(t, "LEGION-10", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-10", Role: claim.RoleTester}
	claims := []supervise.Claim{reviewer, controller, again, unregistered}
	recorder.Restore(ctx, legionProject, claims)
	if counted.scans != 2 {
		t.Fatalf("the first restore asked the store to scan %d conversations; want 2, the reviewer's and the controller's", counted.scans)
	}
	counted.scans = 0
	recorder.Now = func() time.Time { return backfillNow.Add(time.Hour) }
	recorder.Restore(ctx, legionProject, claims)
	if counted.scans != 0 {
		t.Fatalf("the second restore asked the store to scan %d conversations; want none", counted.scans)
	}

	rows, err := st.AgentConversations(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	bySession := map[string]store.AgentConversation{}
	for _, row := range rows {
		bySession[row.Session] = row
	}
	if len(rows) != 3 {
		t.Fatalf("conversations = %+v; want the registered one, the reviewer's and the controller's", rows)
	}
	if got := bySession["ses-reviewer"]; got.Source != store.ConversationScanned || got.Token != reviewer.Token || !got.StartedAt.Equal(ready) ||
		got.Location != reviewer.SessionFile {
		t.Fatalf("the reviewer's conversation = %+v; want it scanned under its token, started when it was last ready, at its file", got)
	}
	if got := bySession["ses-controller"]; got.Source != store.ConversationScanned || got.Token != controller.Token || got.Issue != "" ||
		!got.StartedAt.Equal(backfillNow) {
		t.Fatalf("the controller's conversation = %+v; want it scanned under its token on no issue, started now since it was never ready", got)
	}
	if got := bySession[registered.Session]; got.Source != store.ConversationRegistered || got.Location != registered.Location ||
		!got.StartedAt.Equal(registered.StartedAt) {
		t.Fatalf("the registered conversation = %+v; want it as its registration wrote it, %+v", got, registered)
	}
}

// The boot restores every session the daemon's records hold for a claim of the project, whatever
// the claim's state: the session a queued claim records now, a claim that is over among them (a
// queued claim of an issue that left the workflow for good, claims.over), the one it last abandoned
// (claims.abandoned_session), and each other session it recorded that claim_sessions holds for it,
// so Dispatch reads each of them as that claim's agent once the session stops. The claims are read
// from the store as the boot reads them (store.EveryClaimOfProject). A session other than the one
// its claim records now starts no later than the earliest record of it: when the claim first held
// it, when the claim abandoned it, and a millisecond before the claim's current session started,
// so the registry never reads it as its role's newest. A hold whose claim row an operator deleted
// is the claim its token names, a numbered agent's of the role its name is of; and a session
// claim_sessions holds for one claim is that claim's, though another claim records it as its own.
// Each is recorded on the harness the deployment names for its role, the reviewer's Claude Code.
// The controls, each read from the scans Restore asks of the store, since the store's own insert
// keeps a row it holds: a claim with no session records nothing, a claim of a role whose agents
// are not recorded (the sub-owner's) records none of its sessions, held ones included, a session
// the table holds already keeps its row, a name held for no claim and a hold of another project
// record nothing, and a second restore writes nothing.
func TestTheRecorderRestoresEverySessionTheStoreHoldsForAClaimInAnyState(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := context.Background()
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	controllerReady := backfillNow.Add(-10 * time.Hour)

	// A reviewer whose session ended: queued, its session kept, in an issue still in the workflow.
	queued := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Generation: 3, State: supervise.StateQueued,
		Session: "ses-released", SessionFile: "/sessions/ses-released.jsonl", LastReady: ready,
		Abandoned: supervise.AbandonedSession{Session: "ses-released-before", SessionFile: "/sessions/ses-released-before.jsonl",
			Why: "a fresh session", At: backfillNow.Add(-5 * time.Hour)}}
	// The controller is of no issue, so its queued claim is never over.
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController,
		Generation: 7, State: supervise.StateQueued, Session: "ses-controller", SessionFile: "/sessions/ses-controller.jsonl", LastReady: controllerReady}
	failed := supervise.Claim{Token: token(t, "LEGION-10", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-10",
		Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed, Failure: "its launches failed"}
	// The claims of LEGION-7, LEGION-8 and LEGION-11, issues done before their claims are written
	// below, are over: queued claims of issues that left the workflow for good.
	over := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Generation: 2, State: supervise.StateQueued, Session: registered.Session, SessionFile: "/elsewhere.jsonl", LastReady: ready}
	// An implementer whose session was forgotten before a new one registered: it records no
	// session of its own, only the one it abandoned.
	forgotten := supervise.Claim{Token: token(t, "LEGION-8", claim.RoleImplementer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-8",
		Role: claim.RoleImplementer, Generation: 2, State: supervise.StateQueued,
		Abandoned: supervise.AbandonedSession{Session: "ses-forgotten", SessionFile: "/sessions/ses-forgotten.jsonl",
			Why: "an operator cleared it", At: backfillNow.Add(-7 * time.Hour)}}
	// A reviewer whose own record names the session claim_sessions holds for the queued reviewer,
	// as only a daemon from before the hold let a claim record.
	taker := supervise.Claim{Token: token(t, "LEGION-11", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-11",
		Role: claim.RoleReviewer, Generation: 1, State: supervise.StateQueued, Session: "ses-released-first", SessionFile: "/sessions/taken.jsonl"}
	// The second implementer of LEGION-12, whose claim row an operator deleted, its hold left.
	deleted, err := claim.AgentToken(legionProject, "LEGION-12", claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	// A claim of the sub-owner's role, whose agents are not recorded (agentRole), loaded as the boot
	// would load it, under a token of an agent's shape, which read alone (claimOfToken) would name a
	// tester: its role, not its token, decides.
	subOwnerToken := token(t, "LEGION-13", claim.RoleTester)
	subOwner := supervise.Claim{Token: subOwnerToken, Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-13", Role: claim.RoleSubOwner,
		Generation: 1, State: supervise.StateQueued, Session: "ses-sub-owner", SessionFile: "/sessions/ses-sub-owner.jsonl",
		Abandoned: supervise.AbandonedSession{Session: "ses-sub-owner-before", SessionFile: "/sessions/ses-sub-owner-before.jsonl", Why: "a fresh session"}}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select key, key, $1, 'issue ' || key, 'done', 1, 'done', key, 1 from unnest($2::text[]) as key`,
		legionProject, []string{over.Issue, forgotten.Issue, taker.Issue}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []supervise.Claim{queued, controller, failed, over, forgotten, taker} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	var overTokens []string
	if err := st.Pool().QueryRow(ctx, `select coalesce(array_agg(token order by token), '{}') from claims where project = $1 and over`,
		legionProject).Scan(&overTokens); err != nil {
		t.Fatal(err)
	}
	wantOver := []string{string(over.Token), string(forgotten.Token), string(taker.Token)}
	slices.Sort(wantOver)
	if !slices.Equal(overTokens, wantOver) {
		t.Fatalf("the over claims = %v; want %v, the queued claims of the done issues, and no other", overTokens, wantOver)
	}
	// Each hold as a registration writes it (store.HoldSessions), stamped at the moment the fixture
	// gives it. The controller's earlier session and the implementer's forgotten one were held by
	// the claim_sessions migration, after the controller was last ready and the implementer's session
	// was forgotten.
	for _, held := range []struct {
		project string
		claim   claim.Token
		session string
		at      time.Time
	}{
		{legionProject, queued.Token, "ses-released-first", backfillNow.Add(-8 * time.Hour)},
		{legionProject, queued.Token, "ses-released-before", backfillNow.Add(-6 * time.Hour)},
		{legionProject, queued.Token, "ses-released", backfillNow.Add(-4 * time.Hour)},
		{legionProject, controller.Token, "ses-controller-before", backfillNow.Add(-2 * time.Hour)},
		{legionProject, forgotten.Token, "ses-forgotten", backfillNow.Add(-2 * time.Hour)},
		{legionProject, deleted, "ses-deleted", backfillNow.Add(-9 * time.Hour)},
		{legionProject, subOwnerToken, "ses-sub-owner-held", backfillNow.Add(-9 * time.Hour)},
		{"otherproject", queued.Token, "ses-other-project", backfillNow.Add(-2 * time.Hour)},
	} {
		if _, err := st.HoldSessions(ctx, held.project, held.claim, supervise.RecordedHolds(held.session, "/sessions/2026-10-26T00-00-00_"+held.session+".jsonl")); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `update claim_sessions set recorded_at = $1 where project = $2 and kind = 'session' and name = $3`,
			held.at, held.project, held.session); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values ($1, 'session', 'ses-held-for-none', '')`, legionProject); err != nil {
		t.Fatal(err)
	}

	counted := &scanCounter{Store: st}
	recorder := Recorder{Store: counted, RoleHarness: roleHarness, Roles: claim.Roles,
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	claims, err := st.EveryClaimOfProject(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	claims = append(claims, subOwner)
	recorder.Restore(ctx, legionProject, claims)
	if counted.scans != 7 {
		t.Fatalf("the first restore asked the store to scan %d conversations; want 7, one for each session the history lacks", counted.scans)
	}
	counted.scans = 0
	first, err := st.AgentConversations(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	recorder.Now = func() time.Time { return backfillNow.Add(time.Hour) }
	recorder.Restore(ctx, legionProject, claims)
	if counted.scans != 0 {
		t.Fatalf("the second restore asked the store to scan %d conversations; want none", counted.scans)
	}
	second, err := st.AgentConversations(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the second restore changed the conversations from\n%+v\nto\n%+v; want it to write nothing", first, second)
	}

	bySession := map[string]store.AgentConversation{}
	for _, row := range first {
		bySession[row.Session] = row
	}
	want := map[string]store.AgentConversation{
		"ses-released": {Token: queued.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
			Location: "/sessions/ses-released.jsonl", StartedAt: ready},
		"ses-released-before": {Token: queued.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
			Location: "/sessions/ses-released-before.jsonl", StartedAt: backfillNow.Add(-6 * time.Hour)},
		"ses-released-first": {Token: queued.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
			StartedAt: backfillNow.Add(-8 * time.Hour)},
		"ses-controller": {Token: controller.Token, Role: claim.RoleController, Harness: runtime.BackendOmp,
			Location: "/sessions/ses-controller.jsonl", StartedAt: controllerReady},
		"ses-controller-before": {Token: controller.Token, Role: claim.RoleController, Harness: runtime.BackendOmp,
			StartedAt: controllerReady.Add(-time.Millisecond)},
		"ses-forgotten": {Token: forgotten.Token, Issue: "LEGION-8", Role: claim.RoleImplementer, Harness: runtime.BackendOmp,
			Location: "/sessions/ses-forgotten.jsonl", StartedAt: backfillNow.Add(-7 * time.Hour)},
		"ses-deleted": {Token: deleted, Issue: "LEGION-12", Role: claim.RoleImplementer, Harness: runtime.BackendOmp,
			StartedAt: backfillNow.Add(-9 * time.Hour)},
	}
	if len(first) != len(want)+1 {
		t.Fatalf("conversations = %+v; want the registered one and %d restored: %v", first, len(want), want)
	}
	for session, w := range want {
		got := bySession[session]
		if got.Source != store.ConversationScanned || got.Project != legionProject || got.Token != w.Token || got.Issue != w.Issue ||
			got.Role != w.Role || got.Harness != w.Harness || got.Location != w.Location || !got.StartedAt.Equal(w.StartedAt) ||
			!got.RecordedAt.Equal(backfillNow) {
			t.Errorf("the conversation of %s = %+v; want it scanned under %s on issue %q as %s on %s at %q, started %s, recorded at the first restore's %s",
				session, got, w.Token, w.Issue, w.Role, w.Harness, w.Location, w.StartedAt, backfillNow)
		}
	}
	if got := bySession[registered.Session]; got.Source != store.ConversationRegistered || got.Location != registered.Location ||
		!got.StartedAt.Equal(registered.StartedAt) {
		t.Fatalf("the registered conversation = %+v; want it as its registration wrote it, %+v", got, registered)
	}
}
