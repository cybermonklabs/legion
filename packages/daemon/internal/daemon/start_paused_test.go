package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// A daemon booted with start_paused on an empty database starts nothing until the operator's
// resume. An issue stands in todo with a slot free while three of the rig's admission passes run,
// each of which would admit it were the project running, and the daemon admits it not and launches
// no role of it. The three passes are the controller ticks' own (intake.ControllerTick), each
// logged `admission: pass` with paused true after the issue stood in todo, so the check reads
// passes that ran rather than a span of time. A paused pass reads nothing of the project, so the
// state shows no line to wait in. The resume admits it and launches its architect.
func TestADaemonBootedPausedAdmitsAndLaunchesNothingUntilTheResume(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.StartPaused = true
		cfg.AdmissionCap = 8
	})
	queued := r.issue(1)
	architect := r.token(queued, claim.RoleArchitect)
	r.board.show(queued, "todo")
	r.boot()
	paused := r.state().Paused
	if paused == nil || paused.By.Kind != "operator" || paused.Reason == "" {
		t.Fatalf("the daemon booted with start_paused holds the pause %+v, want one by the operator with its reason", paused)
	}
	r.applyFact("dispatch", "issue-queued", intake.DispatchIssue{Key: queued, Seq: 1, Type: "task", Status: "todo", Title: queued,
		Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	r.eventually("the issue to stand in todo", func() bool {
		return r.count(`select count(*) from issues where key = $1 and status = 'todo'`, queued) == 1
	})
	since := r.mark()
	r.eventually("three paused admission passes of the controller tick after the issue stood in todo", func() bool {
		passes := 0
		for _, line := range r.linesAfter(since, "admission: pass") {
			if line["fact"] == "intake.ControllerTick" && line["paused"] == true {
				passes++
			}
		}
		return passes >= 3
	})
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
