package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAParkedChildsCatchUpEndsAfterAPersonMovesItToARunningStatus(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.apply("child-parked", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog",
		Title: doorChild, Parent: doorRoot, Rank: "V"})
	rig.apply("child-in-progress", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "in_progress",
		Title: doorChild, Parent: doorRoot, Rank: "V"})
	moved := readIssue(t, rig.pool, doorChild)
	if moved.Phase != phase.Done || moved.Status != "in_progress" || moved.Generation != 1 || record.OutOfWorkflow(moved.Status) {
		t.Fatalf("the parked child after a person's in_progress = phase %s, status %s, generation %d; the scenario needs it done at generation 1 under a running status",
			moved.Phase, moved.Status, moved.Generation)
	}

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	root := "LEGION-1"
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: root,
		Parent: &root, Title: "Child", Phase: moved.Phase, Generation: 1, Status: moved.Status})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	subArchitectOn(t, sup, supervise.StateQueued, 1)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", subArchitectCatchUp(1, 1), time.Now()))
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-2"))
	clock := time.Now()
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	for tick := range 8 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 || outboxRows(t, pool) != 0 || strings.Contains(logged.String(), `msg="outbox row waits"`) {
		t.Fatalf("%d publishes, delivered %v with %d rows left, logged:\n%s\nwant the catch-up of the done child finished with no publish and no wait",
			attempts, deliveredKinds(t, delivered), outboxRows(t, pool), logged.String())
	}
}
