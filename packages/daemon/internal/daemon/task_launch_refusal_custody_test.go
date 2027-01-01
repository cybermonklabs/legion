package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func newClosedRetroRig(t *testing.T) *pacedLaunchRig {
	t.Helper()
	const retro = "generated/retro/1/default/build"
	task := dispatch.WorkflowTask{ID: retro, BlockID: retro, Role: "retro", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	return newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
		s.Open, s.Status, s.PullRequests = false, "done", openPullAt(pacedLaunchHead)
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

func TestAnOutsideTaskStartsAfterAStopEndedALaunchThatDispatchNeverGot(t *testing.T) {
	t.Parallel()
	p, _ := newOutsideLaunchRig(t, "default/build")
	p.w.dispatch = newImportingLaunchDispatch(p.dispatch)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	p.waiting(1, staleLaunch.Code)
	if err := store.Transact(p.ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
			return err
		}
		if _, err := store.EndUnstartedOutsideTaskLaunches(ctx, tx, custodyTestIssue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set stopped_by = '' where key = $1`, custodyTestIssue)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stopped := p.launch(); stopped.Launch != 1 || stopped.EndedAt == nil {
		t.Fatalf("the stop left launch %+v, want launch 1 ended", stopped)
	}
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.deliverSettled()
	if next, spawns := p.launch(), len(p.rt.CallsOf("Spawn")); next.Launch != 2 || next.ProcessGeneration == 0 || spawns != 1 {
		t.Fatalf("the pass after the stop left launch %+v after %d spawns, want one process of launch 2", next, spawns)
	}
}

func TestScratchDispatchConfirmsALaunchAfterTheOnesItNeverGot(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRig(t)
	st, sup := r.w.bootStore, r.w.outbox.supervisor
	sup.deps.TaskClaim = st.HasTaskClaim
	r.reconcile("to take the task")
	r.reconcile("to start it")
	_, slot := r.read()
	last, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
	if err != nil || !found || last.Launch != 1 || last.ProcessLocator == nil {
		t.Fatalf("the started launch is %+v, found %t, %v; want launch 1 with its process", last, found, err)
	}
	m, unpin, found, err := sup.MachineOf(r.ctx, last.Claim)
	if err != nil || !found {
		t.Fatalf("load the worker: found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	m.Wait()
	if err := r.rt.Stop(r.ctx, *last.ProcessLocator); err != nil {
		t.Fatal(err)
	}
	gone := runtime.Observation{Locator: *last.ProcessLocator, Kind: runtime.Gone, At: time.Now()}
	if err := m.Handle(r.ctx, supervise.RuntimeObservation{Observation: gone}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if err := st.RecordTaskProcessExit(r.ctx, last); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.RetireReportLaunch(r.ctx, r.issue, slot.Attempt, last.Launch); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		next := last.TaskLaunch
		next.Launch++
		if last, err = st.ReserveTaskLaunch(r.ctx, next, last.TeamRun, last.Claim); err != nil {
			t.Fatal(err)
		}
		if err := st.EndUnstartedTaskLaunch(r.ctx, last); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool().Exec(r.ctx, `update task_agent_launches set process_generation = 1 where issue = $1 and launch = 2`, r.issue); err != nil {
		t.Fatal(err)
	}
	r.reconcile("after two launches that Dispatch never got")
	m.Wait()
	snapshot, _ := r.read()
	attempt, _ := taskAttemptOf(snapshot, slot.Attempt)
	if held := attempt.Launches; len(held) != 2 || !held[0].Retired || held[1].Number != 4 || held[1].Retired {
		t.Fatalf("Dispatch holds launches %+v, want launch 1 retired and launch 4 confirmed", held)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 2 {
		t.Fatalf("the task's process started %d times, want once more for launch 4", spawns)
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
