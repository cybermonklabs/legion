package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALevelResumeDoesNotCarryDesignNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		resume bool
	}{
		{name: "control: the start of an entry carries the owed news"},
		{name: "a level resume", resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Reviewing)
			r.member(reconcileChild, reconcileRoot, phase.Implementing)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.owesOpening(reconcileChild, record.AudienceHolder)
			r.record(record.VersionPair{ArtifactID: reconcileDoc, From: 4, To: 5}, "")
			r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
			r.machine(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
			request := record.SuperviseRequest{Op: "start", Tree: reconcileRoot, Role: claim.RoleImplementer,
				Phase: phase.Implementing, Generation: 1, Entry: 2, Task: "Resume the work.", ResumeTask: tc.resume, ResendEntry: tc.resume}
			run := seedEntryRun(t, r.pool, reconcileChild, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: request.Task}, r.runner.now())
			request.PlanTask, request.Claim = run.Ref.Task().String(), run.Claim
			text, news := saysAtStart(t, r.runner, enqueueID(t, r.pool, r.records, mustOutboxRow(t, reconcileChild, request, r.runner.now())))
			if !strings.Contains(text, request.Task) || (len(news.Items) == 0) != tc.resume {
				t.Fatalf("the start says %q with the news %+v, want its task, and news: %t", text, news, !tc.resume)
			}
		})
	}
}
