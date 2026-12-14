package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A daemon booted with start_paused on an empty database starts nothing until the operator's
// resume. An issue in todo waits in the admission line with a slot free while three of the rig's
// admission passes run, each of which would admit it were the project running, and the daemon
// admits it not and launches no role of it. The resume admits it and launches its architect.
func TestADaemonBootedPausedAdmitsAndLaunchesNothingUntilTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.StartPaused = true
		cfg.AdmissionCap = 8
	})
	r.boot()
	paused := r.state().Paused
	if paused == nil || paused.By.Kind != "operator" || paused.Reason == "" {
		t.Fatalf("the daemon booted with start_paused holds the pause %+v, want one by the operator with its reason", paused)
	}
	queued := r.issue(1)
	architect := r.token(queued, claim.RoleArchitect)
	r.board.show(queued, "todo")
	r.applyFact("dispatch", "issue-queued", intake.DispatchIssue{Key: queued, Seq: 1, Type: "task", Status: "todo", Title: queued,
		Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	r.eventually("the issue to wait in the admission line", func() bool {
		return slices.Contains(r.state().Admission.Waiting, queued)
	})
	time.Sleep(3 * r.cfg.ControllerWakeInterval)
	if state := r.state(); slices.Contains(state.Admission.Active, queued) || r.count(`select count(*) from slots where issue = $1`, queued) != 0 {
		t.Fatalf("the daemon booted paused admitted %s: the admission slots are %v", queued, state.Admission.Active)
	}
	for _, launch := range r.rt.launches() {
		if launch.claim != r.controller() {
			t.Fatalf("the daemon booted paused launched %s, want no role but the controller launched", launch.claim)
		}
	}

	r.resumeProject()
	r.eventually("the resume to admit the issue and launch its architect", func() bool {
		return slices.Contains(r.state().Admission.Active, queued) && len(r.rt.launchesOf(architect)) == 1
	})
}
