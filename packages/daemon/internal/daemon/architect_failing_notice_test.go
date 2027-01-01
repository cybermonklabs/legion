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
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
		Role: claim.RoleArchitect, State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: 3}, LastStartFailure: "pane launch failed"}
	rowsReach := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); outboxRows(t, pool) < want; {
			if time.Now().After(deadline) {
				t.Fatalf("%d rows queued, want %d", outboxRows(t, pool), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	w.architectLaunchesFailing(c)
	rowsReach(2)
	w.architectLaunchesFailing(c)
	c.Budgets.LaunchFailures = 6
	w.architectLaunchesFailing(c)
	rowsReach(3)
	time.Sleep(500 * time.Millisecond)
	if got := len(noticesOfKind(t, pool, "LEGION-1", "worker-died")); got != 2 {
		t.Fatalf("%d notices queued for the architect, want two: one for the crossing at three failed launches, none for its repeat, and one for six", got)
	}
	if got := controllerNoticesOf(t, pool, "LEGION-1"); got != 1 {
		t.Fatalf("the controller was told %d times of the root's architect, want once", got)
	}
}

func TestTheControllerHearsOnceOfARootsArchitectThatCannotStart(t *testing.T) {
	t.Parallel()
	r := newFailedPodRig(t)
	fails := func(ready time.Time) {
		c := supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
			State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: 3}, LastStartFailure: "the session could not be opened", LastReady: ready}
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := r.w.tellRootArchitectCannotStart(ctx, tx, c)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	ready := r.now
	fails(ready)
	r.told(1, "after the architect could not start")
	var reason string
	if err := r.pool.QueryRow(t.Context(), `select payload->>'reason' from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"architect of LEGION-1", "3 starts", "the session could not be opened"} {
		if !strings.Contains(reason, want) {
			t.Errorf("the notice %q does not say %q", reason, want)
		}
	}
	for range 3 {
		r.startFails(claim.RoleArchitect)
	}
	fails(ready)
	r.told(1, "after its pod could not start either and the architect failed again")
	fails(time.Now().Add(time.Hour))
	r.told(2, "after the architect was ready and then could not start")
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
