package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An earlier release's parked-decision notice (record/parked_decision.go:RelayParkedDecision) named
// the decision, the root, where in Dispatch, who and a spec decision's version, and no time:
// ControllerNotice{Kind: ParkedDecisionNotice, Decision: decision.Decision, Root: root.Key, Ref:
// decision.Ref, Actor: decision.Actor, Version: version, Reason: reason}. The branch adds `at`.
// A person's approval reaches the outbox as a design-approved notice that carries when the person
// approved (workflow.DesignApprovedNotice, `at`, from the approval's Dispatch time); when nobody
// in the tree hears it, parkDecision keeps the decision at the runner's clock (`At: now`), and
// the parked-decision notice must name the approval's time, not that one.
func TestAKeptSpecApprovalNamesWhenThePersonApproved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
	approvedAt := time.Now().Add(-6 * time.Hour).UTC().Truncate(time.Second)
	approved, err := record.NoticeOf(workflow.DesignApprovedNotice("LEGION-1", record.DesignStepSpec, 3, "user:alice", approvedAt))
	if err != nil {
		t.Fatal(err)
	}
	if !approved.At.Equal(approvedAt) {
		t.Fatalf("the design-approved notice names %s, want the approval's time %s", approved.At, approvedAt)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
		supervisor: sup, project: "legion", now: time.Now}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", approved, time.Now()))
	if err := runner.notice(ctx, row, approved); err != nil {
		t.Fatal(err)
	}
	kept := parkedDecisions(t, pool)
	if len(kept) != 1 || kept[0].Decision != record.DecisionDesignApproved || kept[0].Actor != "user:alice" {
		t.Fatalf("kept decisions %+v, want one design-approved decision by user:alice", kept)
	}
	if !kept[0].At.Equal(approvedAt) {
		t.Errorf("the parked-decision notice of user:alice's approval at %s names at: %s, the time the daemon kept it",
			approvedAt.Format(time.RFC3339), kept[0].At.Format(time.RFC3339))
	}
}
