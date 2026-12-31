package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func newClosedRetroRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	const retro = "plan/look-back"
	task := dispatch.WorkflowTask{ID: retro, BlockID: retro, Role: "retro", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		s.Open, s.Status, s.PullRequests = false, "done", openPullAt(pacedLaunchHead)
		s.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{task}}
		grantOwnTeamPlan(s)
	})
}

func (p *pacedLaunchRig) refusedUntilConfirmed(revision string) {
	p.t.Helper()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	p.nextPacedRead(1)
	p.waiting(2, staleLaunch.Code)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.nextPacedRead(2)
	p.started(revision)
}

func TestARefusedRetroOfAClosedIssueStartsFromAPacedRead(t *testing.T) {
	t.Parallel()
	newClosedRetroRig(t).refusedUntilConfirmed(pacedLaunchHead)
}

func TestARefusedRetroIsNotAskedAgainOnceItsTeamClosedItsPlan(t *testing.T) {
	t.Parallel()
	p := newClosedRetroRig(t)
	p.lostWhenRefused(func() { closeTeamPlan(p.dispatch.snapshot) })
}

func newOutsideLaunchRig(t *testing.T, key string) (*pacedLaunchRig, *dispatch.WorkflowSnapshot) {
	t.Helper()
	st, take := newOutsideTakeOf(t, key)
	source := outsideBeforeReservationSnapshot(take, true)
	source.Attempts[0].Definition.Repository = pacedLaunchRepo
	if key == "@plan" {
		slot := source.Tasks[0]
		slot.Role, slot.LaunchReady = "planner", false
		source.Attempts[0].Definition.Role = "planner"
		source.Plan, source.Tasks, source.PlanTask = nil, nil, &slot
	}
	team := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true}
	grantTeamPlan(team, take.TeamRun)
	p := runPacedLaunchRig(t, st, &source, key, func(ctx context.Context, p *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		slot := taskSlots(read)[0]
		attempt, _ := taskAttemptOf(read, slot.Attempt)
		return p.w.applyOutsideTask(ctx, read, slot, attempt, p.dispatch)
	})
	p.dispatch.change(func() {
		p.dispatch.team = func() (dispatch.WorkflowSnapshot, error) {
			shown := *team
			shown.Attempts = slices.Clone(team.Attempts)
			return shown, nil
		}
	})
	return p, team
}

func TestARefusedOutsideLaunchStartsFromAPacedRead(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{"a ready task": "default/build", "a plan task that is not launch-ready": "@plan"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := newOutsideLaunchRig(t, key)
			p.refusedUntilConfirmed("")
		})
	}
}

func TestARefusedOutsideLaunchIsNotAskedAgainOnceItsTeamLostItsPlan(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*pacedLaunchRig, *dispatch.WorkflowSnapshot){
		"the team closed its plan": func(_ *pacedLaunchRig, team *dispatch.WorkflowSnapshot) { closeTeamPlan(team) },
		"the team's issue is closed": func(_ *pacedLaunchRig, team *dispatch.WorkflowSnapshot) {
			team.Open = false
		},
		"Dispatch shows the team's issue no more": func(p *pacedLaunchRig, _ *dispatch.WorkflowSnapshot) {
			p.dispatch.team = func() (dispatch.WorkflowSnapshot, error) { return dispatch.WorkflowSnapshot{}, unknownLaunch }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, team := newOutsideLaunchRig(t, "default/build")
			p.lostWhenRefused(func() { lose(p, team) })
		})
	}
}

func TestAFailedReadOfTheTeamsPlanLeavesTheLaunchToThePacedRead(t *testing.T) {
	t.Parallel()
	p, _ := newOutsideLaunchRig(t, "default/build")
	outage, answers := &dispatch.Error{Status: http.StatusBadGateway, Code: "UPSTREAM_DOWN"}, p.dispatch.team
	p.dispatch.change(func() {
		p.dispatch.refuse = func(report.Binding) error {
			p.dispatch.team = func() (dispatch.WorkflowSnapshot, error) { return dispatch.WorkflowSnapshot{}, outage }
			return staleLaunch
		}
	})
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	p.warned(1, outage.Code)
	p.dispatch.change(func() {
		p.dispatch.team, p.dispatch.refuse = answers, func(report.Binding) error { return nil }
	})
	p.nextPacedRead(1)
	p.started("")
}
