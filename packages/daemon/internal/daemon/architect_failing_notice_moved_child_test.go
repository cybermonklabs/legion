package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain: each write of
// LEGION-3's architect claim that crosses a multiple of three failed launches queues its notice in
// the same transaction. The crossing at three beneath LEGION-2 reaches LEGION-2's architect. The
// crossing at six is queued while LEGION-3 is still beneath LEGION-2, and LEGION-3 moves beneath
// LEGION-1 before the outbox takes it. While no architect holds LEGION-1's role the notice reaches
// nobody and stays queued; once one does, it reaches LEGION-1's architect alone: the parent LEGION-3
// has when the notice is sent, not the parent it had when the notice was queued. The crossing at
// nine is finished unsent: LEGION-3's architect starts again before the outbox takes it, which ends
// its premise. LEGION-3's architect then starts with no failures and fails three launches again, and
// that notice reaches LEGION-1's architect alone; LEGION-2, its parent when its first notice opened,
// is told nothing more, and no publish goes outside the two parents.
func TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	supervising := func(child supervise.ClaimState) *supervisor {
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
		architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
		architectClaim(t, sup, "LEGION-3", child)
		return sup
	}
	failing, running := supervising(supervise.StateQueued), supervising(supervise.StateReady)
	publisher := &everyTopicPublisher{holderPublisher: &holderPublisher{}}
	clock := time.Now()
	now := func() time.Time { return clock }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: failing,
		project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	st := outboxTreeStore(t, pool, "LEGION-1")
	st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
	c, err := st.AdmitClaim(ctx, failingArchitect(t, "LEGION-3", 0))
	if err != nil {
		t.Fatal(err)
	}
	write := func(failures, rows int) {
		t.Helper()
		c.Budgets.LaunchFailures = failures
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("write LEGION-3's architect claim at %d failed launches: %v", failures, err)
		}
		if got := outboxRows(t, pool); got != rows {
			t.Fatalf("the claim written at %d failed launches left %d rows queued, want %d", failures, got, rows)
		}
	}
	seen := 0
	run := func(stage string, rows int, want ...string) {
		t.Helper()
		for tick := range 3 {
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("%s: tick %d: %v", stage, tick, err)
			}
			clock = clock.Add(2 * time.Minute)
		}
		_, delivered := publisher.snapshot()
		got := deliveredKinds(t, delivered[seen:])
		seen = len(delivered)
		var wanted []string
		for _, issue := range want {
			wanted = append(wanted, "worker-died to "+issue)
		}
		if !slices.Equal(got, wanted) || outboxRows(t, pool) != rows {
			t.Fatalf("%s: delivered %v with %d rows left, want %v with %d rows left", stage, got, outboxRows(t, pool), wanted, rows)
		}
	}

	write(3, 1)
	run("the first crossing, LEGION-3 beneath LEGION-2", 0, "LEGION-2")
	write(6, 1)
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Grandchild", Phase: phase.Testing, Generation: 1, Status: "testing"})
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	run("the crossing at six, queued beneath LEGION-2 and taken after the move while no architect holds LEGION-1's role", 1)
	publisher.setAbsent()
	run("the crossing at six once LEGION-1's architect holds its role", 0, "LEGION-1")
	write(9, 1)
	runner.supervisor = running
	run("the crossing at nine after the move, LEGION-3's architect running again before the outbox took it", 0)
	runner.supervisor = failing
	write(0, 0)
	write(3, 1)
	run("the next crossing after LEGION-3's architect failed again", 0, "LEGION-1")
	if outside := publisher.triedOutside(t, "LEGION-1", "LEGION-2"); len(outside) != 0 || controllerNoticeRows(t, pool) != 0 {
		t.Fatalf("the outbox tried %v outside the two parents, and %d controller notices were queued; want none", outside, controllerNoticeRows(t, pool))
	}
}
