package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func failingArchitectNotice(t *testing.T, issue string) record.Notice {
	t.Helper()
	c := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: 3},
		LastStartFailure: "pane launch failed"}
	return architectFailingNotice(c, supervise.Limits{LaunchFailures: 3})
}

func TestAChildArchitectsRepeatedFailureReachesItsImmediateParent(t *testing.T) {
	t.Parallel()
	const root, parent, child = "LEGION-1", "LEGION-2", "LEGION-3"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root, supervise.StateWorking, "ses-root-architect")
	architectClaimOn(t, sup, parent, supervise.StateWorking, "ses-parent-architect")
	architectClaim(t, sup, child, supervise.StateQueued)
	st := outboxTreeStore(t, pool, root)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	failed, err := st.AdmitClaim(t.Context(), failingArchitect(t, child, 2))
	if err != nil {
		t.Fatal(err)
	}
	failed.Budgets.LaunchFailures = 3
	if _, err := st.PutClaim(t.Context(), failed); err != nil {
		t.Fatal(err)
	}

	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("deliver the child architect's repeated failure: %v", err)
	}
	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != architectTopic(t, parent) {
		t.Fatalf("the child architect's repeated failure attempted %d sends and delivered %+v, want one actionable notice to its immediate parent %s",
			attempts, delivered, parent)
	}
	notice, ok := delivered[0].payload.(record.Notice)
	if !ok || notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.Failure == nil ||
		notice.Failure.Detail != record.ArchitectLaunchesFailing || notice.Failure.LaunchFailures != (record.FailureBudget{Count: 3, Limit: 3}) ||
		!strings.Contains(notice.Reason, "architect of "+child+" failed") {
		t.Fatalf("the immediate parent received %+v, want the actionable notice identifying %s and its three failed launches", delivered[0].payload, child)
	}
	if _, err := st.PutClaim(t.Context(), failed); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("settle a repeat of the child's failure record: %v", err)
	}
	if sends, _ := publisher.snapshot(); sends != 1 || outboxRows(t, pool) != 0 {
		t.Fatalf("the repeated claim write left %d sends and %d outbox rows, want one send and no remaining row", sends, outboxRows(t, pool))
	}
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
	st := outboxTreeStore(t, pool, "LEGION-1")
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	child, err := st.AdmitClaim(t.Context(), failingArchitect(t, "LEGION-3", 2))
	if err != nil {
		t.Fatal(err)
	}
	child.Budgets.LaunchFailures = 3
	if _, err := st.PutClaim(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	if got := controllerNoticesOf(t, pool, child.Issue); got != 0 {
		t.Fatalf("the child architect's failure queued %d controller notices, want none", got)
	}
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
	now := time.Now().UTC().Truncate(time.Millisecond)
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3},
		now: func() time.Time { return now }}
	st := outboxTreeStore(t, pool, "LEGION-1")
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	c := failingArchitect(t, "LEGION-1", 0)
	c, err := st.AdmitClaim(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	write := func(failures, architect, controller int) {
		t.Helper()
		c.Budgets.LaunchFailures = failures
		c.LastStartFailureAt = now
		if _, err := st.PutClaim(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		if got := len(noticesOfKind(t, pool, c.Issue, "worker-died")); got != architect {
			t.Fatalf("claim written with %d failures: %d architect notices, want %d", failures, got, architect)
		}
		if got := controllerNoticesOf(t, pool, c.Issue); got != controller {
			t.Fatalf("claim written with %d failures: %d controller notices, want %d", failures, got, controller)
		}
	}
	write(2, 0, 0)
	write(3, 1, 1)
	if _, err := pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2`,
		c.Issue, string(record.OutboxKindControllerNotice)); err != nil {
		t.Fatal(err)
	}
	write(3, 1, 0)
	write(5, 1, 0)
	write(6, 2, 0)
	write(0, 2, 0)
	write(3, 3, 0)
	now = now.Add(time.Minute)
	c.State, c.LastReady = supervise.StateReady, now
	write(0, 3, 0)
	now = now.Add(time.Minute)
	c.State = supervise.StateLaunching
	write(2, 3, 0)
	write(3, 4, 1)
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
	if got := len(noticesOfKind(t, pool, issue, "worker-died")); got != 1 {
		t.Fatalf("the committed crossing queued %d notices, want one", got)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where kind = 'notice'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := len(noticesOfKind(t, pool, issue, "worker-died")); got != 0 {
		t.Fatalf("repeating the already committed crossing queued %d notices after delivery, want zero", got)
	}
}

func TestTheControllerHearsOnceOfARootsArchitectThatCannotStart(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	fails := func(ready time.Time, failures int) {
		c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
			State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: failures}, LastStartFailure: "the session could not be opened", LastReady: ready}
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.w.tellRootArchitectCannotStart(ctx, tx, c)
		}); err != nil {
			t.Fatal(err)
		}
	}
	says := func(wanted ...string) {
		var reason string
		if err := r.pool.QueryRow(t.Context(), `select payload->>'reason' from outbox where kind = $1 order by id desc limit 1`, string(record.OutboxKindControllerNotice)).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		for _, want := range append(wanted, "architect of LEGION-1", "the session could not be opened",
			"`legion controller retry --claim "+string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect))+"`") {
			if !strings.Contains(reason, want) {
				t.Errorf("the notice %q does not say %q", reason, want)
			}
		}
	}
	ready := r.now
	fails(ready, 3)
	r.told(1, "after the architect could not start")
	says("its last 3 starts failed")
	fails(ready, 6)
	r.told(1, "after the architect failed again")
	for range 3 {
		r.startFails(claim.RoleArchitect)
	}
	r.told(2, "after its pod could not start either, which stops the issue")
	fails(ready, 9)
	r.told(2, "after the architect failed once more")
	fails(time.Now().Add(time.Hour), 1)
	r.told(3, "after the architect was ready and then could not start")
	says("its last start failed")
}

func TestTheControllerHearsOnceWhenThePodAndTheArchitectFailAtTheSameMoment(t *testing.T) {
	t.Parallel()
	for name, podFirst := range map[string]bool{"the pod first": true, "the architect first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFailedPodRig(t)
			r.updateFails()
			r.updateFails()
			r.told(0, "after two failed tries of an update")
			c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
				Budgets: supervise.Budgets{LaunchFailures: 3}, LastReady: r.now.Add(-time.Hour)}
			r.exec(`update claims set last_ready = $1`, c.LastReady)
			update := runtime.PodFailure{Issue: "LEGION-1", Claim: mustClaimToken(t, "LEGION-1", claim.RoleTester), PodUID: "uid-old", Update: true, At: r.now.Add(time.Minute)}
			first := func(ctx context.Context, tx pgx.Tx) error { return r.w.recordPodFailure(ctx, tx, update) }
			second := func(ctx context.Context, tx pgx.Tx) error { return r.w.tellRootArchitectCannotStart(ctx, tx, c) }
			if !podFirst {
				first, second = second, first
			}
			r.overlap(first, func() error { return store.Transact(t.Context(), r.pool, second) })
			r.told(1, "after the third failed try and the architect's failed starts")
		})
	}
}

func TestTheNoticeOfAnArchitectStandsWhenAPodFailureForgetsAnEarlierStop(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	made := r.now
	for range 3 {
		r.startFails(claim.RoleTester)
	}
	r.finishesATurn(claim.RoleImplementer)
	r.ready(claim.RoleArchitect)
	c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
		Budgets: supervise.Budgets{LaunchFailures: 3}, LastReady: r.now}
	r.now = r.now.Add(time.Minute)
	r.w.now = func() time.Time { return r.now }
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.w.tellRootArchitectCannotStart(ctx, tx, c)
	}); err != nil {
		t.Fatal(err)
	}
	r.want(2, false, "after a stop that an agent ended and an architect that could not start")

	for _, pod := range []string{"uid-1", "uid-2", "uid-3", "uid-4"} {
		r.fails(runtime.PodFailure{PodUID: pod, Frozen: true, Created: made})
	}

	r.want(2, false, "after four pods that froze before an agent was ready again")
}

func TestAConcurrentPodCountResetKeepsTheRootArchitectNotice(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	for range r.w.limits.LaunchFailures {
		r.startFails(claim.RoleTester)
	}
	r.want(1, true, "after the pod failures stopped its issue")

	r.ready(claim.RoleArchitect)
	architect := supervise.Claim{
		Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleArchitect, LastReady: r.now, LastStartFailure: "the session could not be opened",
		Budgets: supervise.Budgets{LaunchFailures: 3},
	}
	r.now = r.now.Add(time.Minute)
	r.w.now = func() time.Time { return r.now }
	tell := func(ctx context.Context, tx pgx.Tx) error {
		return r.w.tellRootArchitectCannotStart(ctx, tx, architect)
	}
	update := runtime.PodFailure{
		Issue: architect.Issue, Claim: architect.Token, Update: true,
		At: r.now.Add(time.Minute), Cause: "the old pod did not go",
	}
	r.overlap(tell, func() error {
		return store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.w.recordPodFailure(ctx, tx, update)
		})
	})
	r.want(2, false, "after the new architect notice and the concurrent reset of the old pod stop")

	architect.Budgets.LaunchFailures = 6
	r.now = r.now.Add(2 * time.Minute)
	r.change(tell)
	r.told(2, "after the architect failed again without becoming ready")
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
