package agenthistory

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const productionClaims = 7508

func ompHarness(claim.Role) runtime.Backend { return runtime.BackendOmp }

func roleHarness(role claim.Role) runtime.Backend {
	if role == claim.RoleReviewer {
		return runtime.BackendClaude
	}
	return runtime.BackendOmp
}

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
	recorder := Recorder{Store: seeded, Harness: roleHarness,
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
	t.Logf("%d claims, %d sessions: restored %d in %v", productionClaims, want, restored, took)
	if restored != want || took > timeBound {
		t.Fatalf("the restore recorded %d of %d sessions in %v; want every one within %v", restored, want, took, timeBound)
	}
}

type scanCounter struct {
	*store.Store
	scans int
}

func (s *scanCounter) ScanConversations(ctx context.Context, cs []store.AgentConversation) (int, error) {
	s.scans += len(cs)
	return s.Store.ScanConversations(ctx, cs)
}

func TestTheRecorderRestoresTheSessionOfALoadedClaimTheTableLacks(t *testing.T) {
	st, _ := migratedStore(t)
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	counted := &scanCounter{Store: st}
	recorder := Recorder{Store: counted, Harness: roleHarness,
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	ctx := context.Background()

	reviewer := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Session: "ses-reviewer", SessionFile: "/sessions/ses-reviewer.jsonl", LastReady: ready,
		SessionRun: supervise.SessionRun{Backend: runtime.BackendOmp}}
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
		got.Location != reviewer.SessionFile || got.Harness != "omp" {
		t.Fatalf("the reviewer's conversation = %+v; want it scanned as omp under its token, started when it was last ready, at its file", got)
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

func TestAnUnreadIssueBackendDoesNotFallbackWhenRecordingHistory(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := t.Context()
	const issue = "LEGION-29"
	c := supervise.Claim{Token: token(t, issue, claim.RoleImplementer), Project: legionProject, Tree: issue, Issue: issue,
		Role: claim.RoleImplementer, Session: "ses-backend-unread"}
	r := Recorder{Store: st, Harness: ompHarness, Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger(),
		HarnessForIssue: func(context.Context, string, claim.Role) (runtime.Backend, error) {
			return "", errors.New("could not read the issue admission")
		}}
	r.Restore(ctx, legionProject, []supervise.Claim{c})
	r.Registered(ctx, c)
	if row, found, err := st.AgentConversation(ctx, c.Session); err != nil || found {
		t.Fatalf("history while the backend is unread = %+v, found %t, error %v; want no row", row, found, err)
	}

	c.SessionRun.Backend = runtime.BackendCodex
	r.Restore(ctx, legionProject, []supervise.Claim{c})
	if row, found, err := st.AgentConversation(ctx, c.Session); err != nil || !found || row.Harness != runtime.BackendCodex {
		t.Fatalf("history with a recorded backend = %+v, found %t, error %v; want Codex", row, found, err)
	}
}

func TestAnEarlierConversationOfAPlansRoleHasTheHarnessOfTheRoleItRunsAs(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := t.Context()
	const issue = "LEGION-29"
	c := supervise.Claim{Token: token(t, issue, "checker"), Project: legionProject, Tree: issue, Issue: issue, Role: "checker",
		Session: "ses-checker", SessionRun: supervise.SessionRun{ServesAs: claim.RoleReviewer}}
	r := Recorder{Store: st, Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger(),
		Harness: func(role claim.Role) runtime.Backend {
			if role == claim.RoleReviewer {
				return runtime.BackendClaude
			}
			return runtime.BackendOmp
		}}
	r.Registered(ctx, c)
	if row, found, err := st.AgentConversation(ctx, c.Session); err != nil || !found || row.Harness != runtime.BackendClaude {
		t.Fatalf("history of a plan's role that runs as the reviewer = %+v, found %t, error %v; want Claude Code", row, found, err)
	}
}

func TestARestoredCurrentSessionOfARegisteredTokenIsRecordedRegistered(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := context.Background()
	registered := registerFirst(t, st)
	ready := registered.StartedAt.Add(30 * time.Minute)
	recorder := Recorder{Store: st, Harness: roleHarness,
		Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	replacing := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Session: "ses-replacing", SessionFile: "/sessions/ses-replacing.jsonl", LastReady: ready}
	reviewer := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Session: "ses-reviewer", SessionFile: "/sessions/ses-reviewer.jsonl", LastReady: ready}
	goneToken := token(t, "LEGION-14", claim.RoleTester)
	goneRegisteredAt := backfillNow.Add(-2 * time.Hour)
	if _, err := st.RegisterConversation(ctx, store.AgentConversation{Session: "ses-gone-registered", Project: legionProject, Issue: "LEGION-14",
		Role: claim.RoleTester, Token: goneToken, Harness: runtime.BackendOmp, Location: "/sessions/ses-gone-registered.jsonl",
		StartedAt: goneRegisteredAt, RecordedAt: goneRegisteredAt}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.HoldSessions(ctx, legionProject, goneToken, supervise.RecordedHolds("ses-gone-held", "/sessions/ses-gone-held.jsonl")); err != nil {
		t.Fatal(err)
	}
	goneHeldAt := goneRegisteredAt.Add(time.Hour)
	if _, err := st.Pool().Exec(ctx, `update claim_sessions set recorded_at = $1 where project = $2 and kind = 'session' and name = 'ses-gone-held'`,
		goneHeldAt, legionProject); err != nil {
		t.Fatal(err)
	}
	recorder.Restore(ctx, legionProject, []supervise.Claim{replacing, reviewer})
	if got, found, err := st.AgentConversation(ctx, "ses-gone-held"); err != nil || !found || got.Source != store.ConversationRegistered ||
		!got.StartedAt.Equal(goneHeldAt) || got.Token != goneToken {
		t.Fatalf("the session held for a claim whose row is gone = %+v (found %t, %v); want it registered under %s, started when it was held", got, found, err, goneToken)
	}
	got, found, err := st.AgentConversation(ctx, "ses-replacing")
	if err != nil || !found || got.Source != store.ConversationRegistered || !got.StartedAt.Equal(ready) || got.Token != registered.Token {
		t.Fatalf("the replacing session = %+v (found %t, %v); want it registered under %s, started when it was last ready", got, found, err, registered.Token)
	}
	if got, found, err := st.AgentConversation(ctx, "ses-reviewer"); err != nil || !found || got.Source != store.ConversationScanned {
		t.Fatalf("the reviewer's session = %+v (found %t, %v); want it scanned, its token having no registered session", got, found, err)
	}
	fresh := store.AgentConversation{Session: "ses-raced", Project: legionProject, Issue: registered.Issue, Role: registered.Role, Token: registered.Token,
		Harness: runtime.BackendOmp, Location: "/sessions/fresh.jsonl", StartedAt: backfillNow, RecordedAt: backfillNow}
	if _, err := st.RegisterConversation(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	stale := fresh
	stale.Location, stale.StartedAt, stale.Source = "/sessions/stale.jsonl", ready, store.ConversationRegistered
	if n, err := st.ScanConversations(ctx, []store.AgentConversation{stale}); err != nil || n != 0 {
		t.Fatalf("a restore's registered copy of a session registered since recorded %d, %v; want nothing", n, err)
	}
	if got, _, err := st.AgentConversation(ctx, "ses-raced"); err != nil || got.Location != fresh.Location || !got.StartedAt.Equal(fresh.StartedAt) {
		t.Fatalf("the session registered while the restore ran = %+v, %v; want its registration's path and start kept", got, err)
	}
}

func TestARegistrationReplacesTheStartTheRestoreEstimated(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := context.Background()
	first := registerFirst(t, st)
	lastReady := first.StartedAt.Add(30 * time.Minute)
	booted := backfillNow
	recorder := Recorder{Store: st, Harness: roleHarness, Now: func() time.Time { return booted }, Log: (&logs{}).logger()}

	replacing := supervise.Claim{Token: first.Token, Project: legionProject, Tree: "LEGION-1", Issue: first.Issue, Role: first.Role,
		Session: "ses-insert-failed", SessionFile: "/sessions/ses-insert-failed.jsonl", LastReady: lastReady}
	recorder.Restore(ctx, legionProject, []supervise.Claim{replacing})
	restored, found, err := st.AgentConversation(ctx, replacing.Session)
	if err != nil || !found || restored.Source != store.ConversationRegistered || !restored.StartedAt.Equal(lastReady) {
		t.Fatalf("after the reboot the session whose history insert failed = %+v (found %t, %v); want it registered at its estimated start %s, so the mirror writes it",
			restored, found, err, lastReady)
	}

	registeredAt := booted.Add(time.Hour)
	recorder.Now = func() time.Time { return registeredAt }
	recorder.Registered(ctx, replacing)
	if got, _, err := st.AgentConversation(ctx, replacing.Session); err != nil || !got.StartedAt.Equal(registeredAt) {
		t.Fatalf("after its registration the restored session = %+v, %v; want its start replaced by the registration's %s", got, err, registeredAt)
	}

	again := supervise.Claim{Token: first.Token, Project: legionProject, Tree: "LEGION-1", Issue: first.Issue, Role: first.Role,
		Session: first.Session, SessionFile: first.Location}
	recorder.Now = func() time.Time { return registeredAt.Add(time.Hour) }
	recorder.Registered(ctx, again)
	if got, _, err := st.AgentConversation(ctx, first.Session); err != nil || !got.StartedAt.Equal(first.StartedAt) {
		t.Fatalf("a registered session that registers again = %+v, %v; want its first registration's start %s kept", got, err, first.StartedAt)
	}
}

func TestTheSessionOfAMissingClaimWhoseTokenNamesNoRoleHasATitleWithoutThatName(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := t.Context()
	const issue = "LEGION-30"
	recorder := Recorder{Store: st, Harness: roleHarness, Now: func() time.Time { return backfillNow }, Log: (&logs{}).logger()}
	sessions := []struct {
		agent          claim.Agent
		session, title string
	}{
		{claim.PodPlace(2), "ses-in-a-place", "Legion agent · LEGION-30"},
		{"task-0123456789abcdef01234567", "ses-of-a-task", "Legion agent · LEGION-30"},
		{"implementer-2", "ses-numbered", "Legion implementer · LEGION-30"},
		{"checker", "ses-of-a-plans-role", "Legion checker · LEGION-30"},
	}
	for _, held := range sessions {
		token, err := claim.AgentToken(legionProject, issue, held.agent)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.HoldSessions(ctx, legionProject, token, supervise.RecordedHolds(held.session, "/sessions/"+held.session+".jsonl")); err != nil {
			t.Fatal(err)
		}
	}

	recorder.Restore(ctx, legionProject, nil)

	for _, held := range sessions {
		row, found, err := st.AgentConversation(ctx, held.session)
		if err != nil || !found {
			t.Errorf("the conversation of %s: found %t, error %v; want it recorded, since an answer to a late message starts from it", held.session, found, err)
			continue
		}
		if entry, why := entryOf(row); why != "" || entry.Title != held.title {
			t.Errorf("the entry of %s has the title %q, left out because %q; want the title %q", held.session, entry.Title, why, held.title)
		}
	}
}

func TestTheRecorderRestoresEverySessionTheStoreHoldsForAClaimInAnyState(t *testing.T) {
	st, _ := migratedStore(t)
	ctx := context.Background()
	registered := registerFirst(t, st)
	ready := backfillNow.Add(-3 * time.Hour)
	controllerReady := backfillNow.Add(-10 * time.Hour)

	released := supervise.Claim{Token: token(t, "LEGION-9", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-9",
		Role: claim.RoleReviewer, Generation: 3, State: supervise.StateQueued,
		Session: "ses-released", SessionFile: "/sessions/ses-released.jsonl", LastReady: ready,
		Abandoned: supervise.AbandonedSession{Session: "ses-released-before", SessionFile: "/sessions/ses-released-before.jsonl",
			Why: "a fresh session", At: backfillNow.Add(-5 * time.Hour)}}
	controller := supervise.Claim{Token: claim.ControllerToken(legionProject), Project: legionProject, Role: claim.RoleController,
		Generation: 7, State: supervise.StateQueued, Session: "ses-controller", SessionFile: "/sessions/ses-controller.jsonl", LastReady: controllerReady}
	failed := supervise.Claim{Token: token(t, "LEGION-10", claim.RoleTester), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-10",
		Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed, Failure: "its launches failed"}
	retired := supervise.Claim{Token: registered.Token, Project: legionProject, Tree: "LEGION-1", Issue: registered.Issue, Role: registered.Role,
		Generation: 2, State: supervise.StateQueued, Session: registered.Session, SessionFile: "/elsewhere.jsonl", LastReady: ready}
	forgotten := supervise.Claim{Token: token(t, "LEGION-8", claim.RoleImplementer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-8",
		Role: claim.RoleImplementer, Generation: 2, State: supervise.StateQueued,
		Abandoned: supervise.AbandonedSession{Session: "ses-forgotten", SessionFile: "/sessions/ses-forgotten.jsonl",
			Why: "an operator cleared it", At: backfillNow.Add(-7 * time.Hour)}}
	taker := supervise.Claim{Token: token(t, "LEGION-11", claim.RoleReviewer), Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-11",
		Role: claim.RoleReviewer, Generation: 1, State: supervise.StateQueued, Session: "ses-released-first", SessionFile: "/sessions/taken.jsonl"}
	deleted, err := claim.AgentToken(legionProject, "LEGION-12", claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	subOwnerToken := token(t, "LEGION-13", claim.RoleTester)
	subOwner := supervise.Claim{Token: subOwnerToken, Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-13", Role: claim.RoleSubOwner,
		Generation: 1, State: supervise.StateQueued, Session: "ses-sub-owner", SessionFile: "/sessions/ses-sub-owner.jsonl",
		Abandoned: supervise.AbandonedSession{Session: "ses-sub-owner-before", SessionFile: "/sessions/ses-sub-owner-before.jsonl", Why: "a fresh session"}}
	for _, c := range []supervise.Claim{released, controller, failed, retired, forgotten, taker} {
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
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
		{legionProject, deleted, "ses-deleted", backfillNow.Add(-9 * time.Hour)},
		{legionProject, subOwnerToken, "ses-sub-owner-held", backfillNow.Add(-9 * time.Hour)},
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

	counted := &scanCounter{Store: st}
	recorder := Recorder{Store: counted, Harness: roleHarness,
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
		"ses-released": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
			Location: "/sessions/ses-released.jsonl", StartedAt: ready},
		"ses-released-before": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
			Location: "/sessions/ses-released-before.jsonl", StartedAt: backfillNow.Add(-6 * time.Hour)},
		"ses-released-first": {Token: released.Token, Issue: "LEGION-9", Role: claim.RoleReviewer, Harness: runtime.BackendClaude,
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
