package agenthistory

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim the daemon loads at boot with a recorded session is the daemon's own record of an agent
// it ran, before it recorded registrations among them: Recorder.Restore records it as a scanned
// conversation of that agent where the table holds none of the session, started when the claim was
// last ready, so the mirror's boot batch writes its registry entry. The controls: a session the
// table already holds as a registration keeps the row its registration wrote, a claim with no
// session records nothing, and a second restore of the same claims writes nothing more.
func TestTheRecorderRestoresTheSessionOfALoadedClaimTheTableLacks(t *testing.T) {
	st, _ := migratedStore(t)
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	recorder := Recorder{Store: st, Harness: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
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
	recorder.Now = func() time.Time { return backfillNow.Add(time.Hour) }
	recorder.Restore(ctx, legionProject, claims)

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
// the claim's state: the session a released or retired claim records now, the one it last abandoned
// (claims.abandoned_session), and each other session it recorded that claim_sessions holds for it,
// so Dispatch reads each of them as that claim's agent once the session stops. The claims are read
// from the store as the boot reads them (store.EveryClaimOfProject). A session other than the one
// its claim records now starts no later than the earliest record of it: when the claim first held
// it, when the claim abandoned it, and a millisecond before the claim's current session started,
// so the registry never reads it as its role's newest. The controls: a claim with no session records
// nothing, a session the table holds already keeps its row, a name held for no claim and a hold of
// another project record nothing, and a second restore writes nothing.
func TestTheRecorderRestoresEverySessionTheStoreHoldsForAClaimInAnyState(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := context.Background()
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	controllerReady := backfillNow.Add(-10 * time.Hour)

	released := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Generation: 3, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-released", SessionFile: "/sessions/ses-released.jsonl", LastReady: ready,
		Abandoned: supervise.AbandonedSession{Session: "ses-released-before", SessionFile: "/sessions/ses-released-before.jsonl",
			Why: "a fresh session", At: backfillNow.Add(-5 * time.Hour)}}
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController,
		Generation: 7, State: supervise.StateRetired, Session: "ses-controller", SessionFile: "/sessions/ses-controller.jsonl", LastReady: controllerReady}
	failed := supervise.Claim{Token: token(t, "LEGION-10", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-10",
		Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed, Failure: "its launches failed"}
	retired := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Generation: 2, State: supervise.StateRetired, Session: registered.Session, SessionFile: "/elsewhere.jsonl", LastReady: ready}
	// An implementer retired after its session was forgotten, before a new one registered: it
	// records no session of its own, only the one it abandoned.
	forgotten := supervise.Claim{Token: token(t, "LEGION-8", claim.RoleImplementer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-8",
		Role: claim.RoleImplementer, Generation: 2, State: supervise.StateRetired,
		Abandoned: supervise.AbandonedSession{Session: "ses-forgotten", SessionFile: "/sessions/ses-forgotten.jsonl",
			Why: "an operator cleared it", At: backfillNow.Add(-7 * time.Hour)}}
	for _, c := range []supervise.Claim{released, controller, failed, retired, forgotten} {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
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
		{legionProject, released.Token, "ses-released-first", backfillNow.Add(-8 * time.Hour)},
		{legionProject, released.Token, "ses-released-before", backfillNow.Add(-6 * time.Hour)},
		{legionProject, released.Token, "ses-released", backfillNow.Add(-4 * time.Hour)},
		{legionProject, controller.Token, "ses-controller-before", backfillNow.Add(-2 * time.Hour)},
		{legionProject, forgotten.Token, "ses-forgotten", backfillNow.Add(-2 * time.Hour)},
		{"otherproject", released.Token, "ses-other-project", backfillNow.Add(-2 * time.Hour)},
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

	recorder := Recorder{Store: st, Harness: func(claim.Role) runtime.Backend { return runtime.BackendOmp },
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	claims, err := st.EveryClaimOfProject(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	recorder.Restore(ctx, legionProject, claims)
	first, err := st.AgentConversations(ctx, legionProject)
	if err != nil {
		t.Fatal(err)
	}
	recorder.Now = func() time.Time { return backfillNow.Add(time.Hour) }
	recorder.Restore(ctx, legionProject, claims)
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
		"ses-released": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Location: "/sessions/ses-released.jsonl", StartedAt: ready},
		"ses-released-before": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Location: "/sessions/ses-released-before.jsonl",
			StartedAt: backfillNow.Add(-6 * time.Hour)},
		"ses-released-first": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, StartedAt: backfillNow.Add(-8 * time.Hour)},
		"ses-controller":     {Token: controller.Token, Role: claim.RoleController, Location: "/sessions/ses-controller.jsonl", StartedAt: controllerReady},
		"ses-controller-before": {Token: controller.Token, Role: claim.RoleController,
			StartedAt: controllerReady.Add(-time.Millisecond)},
		"ses-forgotten": {Token: forgotten.Token, Issue: "LEGION-8", Role: claim.RoleImplementer, Location: "/sessions/ses-forgotten.jsonl",
			StartedAt: backfillNow.Add(-7 * time.Hour)},
	}
	if len(first) != len(want)+1 {
		t.Fatalf("conversations = %+v; want the registered one and %d restored: %v", first, len(want), want)
	}
	for session, w := range want {
		got := bySession[session]
		if got.Source != store.ConversationScanned || got.Project != legionProject || got.Token != w.Token || got.Issue != w.Issue ||
			got.Role != w.Role || got.Harness != runtime.BackendOmp || got.Location != w.Location || !got.StartedAt.Equal(w.StartedAt) ||
			!got.RecordedAt.Equal(backfillNow) {
			t.Errorf("the conversation of %s = %+v; want it scanned under %s on issue %q as %s at %q, started %s, recorded at the first restore's %s",
				session, got, w.Token, w.Issue, w.Role, w.Location, w.StartedAt, backfillNow)
		}
	}
	if got := bySession[registered.Session]; got.Source != store.ConversationRegistered || got.Location != registered.Location ||
		!got.StartedAt.Equal(registered.StartedAt) {
		t.Fatalf("the registered conversation = %+v; want it as its registration wrote it, %+v", got, registered)
	}
}
