package daemon

import (
	"context"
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
