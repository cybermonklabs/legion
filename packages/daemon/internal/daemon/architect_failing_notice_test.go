package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	rowsReach(1)
	w.architectLaunchesFailing(c)
	c.Budgets.LaunchFailures = 6
	w.architectLaunchesFailing(c)
	rowsReach(2)
	time.Sleep(500 * time.Millisecond)
	if got := outboxRows(t, pool); got != 2 {
		t.Fatalf("%d rows queued, want two: one for the crossing at three failed launches, none for its repeat, and one for six", got)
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
