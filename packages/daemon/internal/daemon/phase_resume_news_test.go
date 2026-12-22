package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A level resume sends its own text, even when an entry start would carry owed design news.
func TestALevelResumeDoesNotCarryDesignNews(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Reviewing)
	child := r.member(reconcileChild, reconcileRoot, phase.Implementing)
	r.told(reconcileChild, record.AudienceHolder, 4)
	r.owesOpening(reconcileChild, record.AudienceHolder)
	r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
	token := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, "", 1)
	request := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Resume the work."}
	run := seedEntryRun(t, r.pool, reconcileChild, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: request.Task}, r.runner.now())
	request.PlanTask, request.Claim = run.Ref.Task().String(), run.Claim
	entry, _, err := r.runner.startNewsOf(r.ctx, record.OutboxRow{}, child, request, run, nil, false, token)
	if err != nil || len(entry.news) == 0 {
		t.Fatalf("the entry control carried %+v, error %v; want owed news", entry, err)
	}
	request.ResumeTask, request.ResendEntry = true, true
	resume, finished, err := r.runner.startNewsOf(r.ctx, record.OutboxRow{}, child, request, run, nil, false, token)
	if err != nil || finished || resume.task != request.Task || len(resume.news) != 0 {
		t.Fatalf("the level resume carried %+v, finished %v, error %v; want its text and no news", resume, finished, err)
	}
}
