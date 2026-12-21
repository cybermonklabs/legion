package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestApprovalNewsReachesTheOwnerOfAnAcceptanceFirstTask(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Implementing)
	child := r.member(reconcileChild, reconcileRoot, phase.Admitted)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	r.told(reconcileChild, record.AudienceHolder, 4)
	owner := r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateIdle, "", 0)
	r.inTx(func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: reconcileChild, Generation: 1, Version: 2, ArtifactID: "plan-acceptance",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now()}
		task := record.PlanTask{Issue: reconcileChild, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Accept input.",
			State: record.TaskWaiting, Requirements: []stepplan.RequirementRef{{Issue: reconcileRoot, Block: "r2"}}}
		step := record.PlanStep{Issue: reconcileChild, Generation: 1, Task: "a", Position: 1, Role: "acceptance", AgentKey: "owner",
			Type: stepplan.BuiltinRoles()["acceptance"].Type}
		if err := r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		_, err := seedIssueAt(r.ctx, tx, r.records, child, phase.Accepting)
		return err
	})
	r.record(reconcilePair, "")
	root := readIssue(t, r.pool, reconcileRoot)
	got, err := r.runner.newsForStart(r.ctx, *root, record.SuperviseRequest{Op: "start", Role: claim.RoleArchitect, News: true}, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !got.says || !strings.Contains(got.task, reconcileChild) || !strings.Contains(got.task, `"r2" changed`) ||
		strings.Contains(got.task, "request_backward_move") {
		t.Fatalf("owner's news = %q, want the accepting task's approved change without a move-back instruction", got.task)
	}
}
