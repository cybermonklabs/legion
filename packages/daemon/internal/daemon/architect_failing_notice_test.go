package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func failingArchitectNotice(t *testing.T, issue string) record.Notice {
	t.Helper()
	c := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: 3},
		LastStartFailure: "pane launch failed"}
	return architectFailingNotice(c, supervise.Limits{LaunchFailures: 3})
}

func TestAChildArchitectsRepeatedFailureReachesItsCurrentParentAlone(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-3", supervise.StateQueued)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", failingArchitectNotice(t, "LEGION-3"), time.Now()))
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Grandchild", Phase: phase.Testing, Generation: 1, Status: "testing"})
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-1") || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want the failure once to LEGION-1, the parent LEGION-3 was moved under, and not to LEGION-2",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func TestAChildArchitectsFailureIsDroppedOnceTheChildRunsAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-3", supervise.StateReady)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", failingArchitectNotice(t, "LEGION-3"), time.Now()))
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 0 || outboxRows(t, pool) != 0 {
		t.Fatalf("delivered %v with %d rows left, want nothing delivered and the row finished: the child architect started again",
			deliveredKinds(t, delivered), outboxRows(t, pool))
	}
}

func TestAChildArchitectsOtherFailureReachesItsParentThoughTheChildRunsAgain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	architectClaim(t, sup, "LEGION-3", supervise.StateReady)
	failed := record.Notice{Kind: "worker-died", Role: claim.RoleArchitect, Phase: phase.Testing,
		Reason: "LEGION-3's own architect failed at its acceptance", Failure: &record.NoticeFailure{Cause: string(supervise.CauseCyberPolicy)}}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-3", failed, time.Now()))
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-2") {
		t.Fatalf("delivered %v, want the child architect's failure once to its parent LEGION-2: only the notice of failing launches ends when the child runs",
			deliveredKinds(t, delivered))
	}
}

func TestAChildArchitectsRepeatedFailureGoesToItsParentNotPastAFailedParent(t *testing.T) {
	t.Parallel()
	root, child := "LEGION-1", "LEGION-2"
	tree := map[string]record.Issue{
		root:       {Key: root, Project: "LEGION", Tree: root},
		child:      {Key: child, Project: "LEGION", Tree: root, Parent: &root},
		"LEGION-3": {Key: "LEGION-3", Project: "LEGION", Tree: root, Parent: &child},
	}
	notice := failingArchitectNotice(t, "LEGION-3")
	runs := func(token claim.Token) bool { return token != mustClaimToken(t, "LEGION-2", claim.RoleArchitect) }
	got, err := noticeArchitect("legion", tree, tree["LEGION-3"], notice, runs)
	if err != nil {
		t.Fatal(err)
	}
	if want := mustClaimToken(t, "LEGION-2", claim.RoleArchitect); got != want {
		t.Fatalf("the notice of LEGION-3's failing launches goes to %s, want %s, its current parent's architect, though that one does not run", got, want)
	}
}

func TestEachCrossingOfAnArchitectsFailedLaunchesQueuesItsOwnNotice(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	logs := &syncBuffer{}
	w := &workflowRuntime{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	st := outboxTreeStore(t, pool, "LEGION-1")
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	c := failingArchitect(t, "LEGION-1", 0)
	c, err := st.AdmitClaim(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	// LEGION-1 is a tree root, so the first crossing also writes the daemon's one warning that its architect cannot
	// start; no agent or person is told, and the architect was not ready since, so later crossings warn no more.
	for _, step := range []struct{ failures, notices, warned int }{{2, 0, 0}, {3, 1, 1}, {3, 1, 1}, {5, 1, 1}, {6, 2, 1}, {0, 2, 1}, {3, 3, 1}} {
		c.Budgets.LaunchFailures = step.failures
		if _, err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if got := outboxRows(t, pool); got != step.notices {
			t.Fatalf("claim written with %d failures: %d notice rows, want %d", step.failures, got, step.notices)
		}
		if got := queuedOf(t, pool, c.Issue); got != step.notices {
			t.Fatalf("claim written with %d failures: %d rows tell someone of %s, want only its %d architect notices", step.failures, got, c.Issue, step.notices)
		}
		if got := len(cannotStartLogged(t, logs, c.Issue)); got != step.warned {
			t.Fatalf("claim written with %d failures: the daemon warned %d times that the root's architect cannot start, want %d", step.failures, got, step.warned)
		}
	}
}

func TestAnArchitectsFailureNoticeCommitsWithTheClaimAtTheCrossing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	const issue = "LEGION-1"
	st := outboxTreeStore(t, pool, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	sup.deps.Limits.LaunchFailures = w.limits.LaunchFailures
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	sup.deps.ExitAwaits = func(context.Context, supervise.Claim) (bool, error) { return false, nil }
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	c := supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		State: supervise.StateReady, Generation: 3, Budgets: supervise.Budgets{LaunchFailures: 2},
		LastStartFailure: supervise.UnproductiveExit, Locator: pluginTestLocator(token)}
	c, err := st.AdmitClaim(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sup.restore(ctx, []supervise.Claim{c}); err != nil {
		t.Fatal(err)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("supervisor did not restore the architect")
	}
	if _, err := pool.Exec(ctx, `alter table outbox add constraint refuse_failure_notice check (payload->'failure' is null)`); err != nil {
		t.Fatal(err)
	}
	exit := supervise.RequestExit{Claim: token, Generation: 3, Reason: "done"}
	if err := m.Handle(ctx, exit); err == nil {
		t.Fatal("the claim write committed despite the database refusing the notice at its crossing")
	}
	held, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || held.Budgets.LaunchFailures != 2 || outboxRows(t, pool) != 0 {
		t.Fatalf("refused crossing left %d failed launches (found %t, err %v), want two and no notice",
			held.Budgets.LaunchFailures, found, err)
	}
	if _, err := pool.Exec(ctx, `alter table outbox drop constraint refuse_failure_notice`); err != nil {
		t.Fatal(err)
	}
	c.State, c.Locator, c.Budgets.LaunchFailures = supervise.StateQueued, nil, 3
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("retry the claim write: %v", err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("the committed crossing queued %d notices, want one", got)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where kind = 'notice'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("repeating the already committed crossing queued %d notices after delivery, want zero", got)
	}
}

func TestTheFailingArchitectsNoticeNamesItsLatestFailure(t *testing.T) {
	t.Parallel()
	died := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	c := supervise.Claim{Issue: "LEGION-1", Role: claim.RoleArchitect, Budgets: supervise.Budgets{LaunchFailures: 3},
		PendingCause: supervise.CauseDied, LastDeathCause: "exit 137", LastDeathAt: died,
		LastStartFailure: "spawn refused", LastStartFailureAt: died.Add(time.Minute)}
	if got := architectFailingNotice(c, supervise.Limits{LaunchFailures: 3}).Failure.Cause; got != string(supervise.CauseLaunchRefused) {
		t.Fatalf("a refused spawn after a death is told as %q, want %q", got, supervise.CauseLaunchRefused)
	}
	c.LastDeathAt = died.Add(2 * time.Minute)
	if got := architectFailingNotice(c, supervise.Limits{LaunchFailures: 3}).Failure.Cause; got != string(supervise.CauseDied) {
		t.Fatalf("a death after a refused spawn is told as %q, want %q", got, supervise.CauseDied)
	}
}

func TestAnExhaustedClaimsFactIsKeyedAsTheFailedClaimItIsStoredAs(t *testing.T) {
	t.Parallel()
	c := supervise.Claim{Token: mustClaimToken(t, "LEGION-3", claim.RoleImplementer), Generation: 4}
	if got, want := terminalEventID(c, supervise.StateExhausted), terminalEventID(c, supervise.StateFailed); got != want {
		t.Fatalf("the exhausted claim's fact is %q, want %q, the key a daemon of the previous release looks for at its boot", got, want)
	}
}
