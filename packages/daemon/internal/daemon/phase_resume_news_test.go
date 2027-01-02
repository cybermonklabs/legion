package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALevelResumeDoesNotCarryDesignNews(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	_ = r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	_ = r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
	request := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Resume the work."}
	run := seedEntryRun(t, r.pool, reconcileChild, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: request.Task}, r.runner.now())
	request.PlanTask, request.Claim = run.Ref.Task().String(), run.Claim
	request.ResumeTask, request.ResendEntry = true, true
}
