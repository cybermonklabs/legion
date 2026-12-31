package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain: LEGION-3's
// architect fails three launches beneath LEGION-2, and the notice of that crossing reaches
// LEGION-2's architect. Its failure goes on to six launches while it is still beneath LEGION-2,
// and LEGION-3 moves beneath LEGION-1 before the outbox takes that notice, so the notice reaches
// LEGION-1's architect alone: the parent it has when the notice is sent, not the parent it had
// when the notice was queued. Its failure goes on to nine launches, but LEGION-3's architect
// starts again before the outbox takes that notice, so the notice is finished unsent: the running
// child ended its premise. LEGION-3's architect then fails three launches again, and that notice
// reaches LEGION-1's architect alone, its parent now; LEGION-2, its parent when its first notice
// opened, is told nothing more.
func TestAMovedChildArchitectsFailureReachesOnlyItsCurrentParentOnceItFailsAgain(t *testing.T) {
	t.Parallel()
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
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: failing,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	w := &workflowRuntime{log: quietLogger(), pool: pool, records: records, limits: supervise.Limits{LaunchFailures: 3}}
	c := supervise.Claim{Token: mustClaimToken(t, "LEGION-3", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-3",
		Role: claim.RoleArchitect, State: supervise.StateLaunching, LastStartFailure: "pane launch failed"}
	crossing := func(failures int) {
		t.Helper()
		c.Budgets.LaunchFailures = failures
		w.architectLaunchesFailing(c)
		for deadline := time.Now().Add(10 * time.Second); outboxRows(t, pool) != 1; {
			if time.Now().After(deadline) {
				t.Fatalf("%d rows queued after the crossing at %d failed launches, want its one notice", outboxRows(t, pool), failures)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	seen := 0
	run := func(stage string, want ...string) {
		t.Helper()
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("%s: run: %v", stage, err)
		}
		_, delivered := publisher.snapshot()
		got := deliveredKinds(t, delivered[seen:])
		seen = len(delivered)
		var wanted []string
		for _, issue := range want {
			wanted = append(wanted, "worker-died to "+issue)
		}
		if !slices.Equal(got, wanted) || outboxRows(t, pool) != 0 {
			t.Fatalf("%s: delivered %v with %d rows left, want %v and every row finished", stage, got, outboxRows(t, pool), wanted)
		}
	}

	crossing(3)
	run("the first crossing, LEGION-3 beneath LEGION-2", "LEGION-2")
	crossing(6)
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Grandchild", Phase: phase.Testing, Generation: 1, Status: "testing"})
	run("the crossing at six, queued beneath LEGION-2 and taken after the move", "LEGION-1")
	crossing(9)
	runner.supervisor = running
	run("the crossing at nine after the move, LEGION-3's architect running again before the outbox took it")
	runner.supervisor = failing
	crossing(3)
	run("the next crossing after LEGION-3's architect failed again", "LEGION-1")
}
