package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (p *pacedLaunchRig) refusedUntilConfirmed(refusal *dispatch.Error, revision string) {
	p.t.Helper()
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return refusal } })
	p.deliverSettled()
	p.waiting(1, refusal.Code)
	p.nextPacedRead(1)
	p.waiting(2, refusal.Code)
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return nil } })
	p.nextPacedRead(2)
	p.started(revision)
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
		return p.w.applyOutsideTask(ctx, read, slot, attempt, p.dispatch, nil)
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
			p.refusedUntilConfirmed(staleLaunch, "")
		})
	}
}

func TestAnOutsideTaskStartsAfterAStopEndedALaunchThatDispatchNeverGot(t *testing.T) {
	t.Parallel()
	p, _ := newOutsideLaunchRig(t, "default/build")
	p.dispatch.change(func() { p.dispatch.refuse = func(report.Binding) error { return staleLaunch } })
	p.deliverSettled()
	if held := p.dispatch.snapshot.Attempts[0].Launches; len(held) != 0 {
		t.Fatalf("Dispatch holds launches %+v, want none", held)
	}
	p.startsAfterAStop()
}

func TestAnOutsideTaskStartsAfterAStopEndedALaunchThatDispatchConfirmed(t *testing.T) {
	t.Parallel()
	p, _ := newOutsideLaunchRig(t, "default/build")
	p.refuseBeforeTheProcess(staleLaunch)
	p.deliverSettled()
	if held := p.dispatch.snapshot.Attempts[0].Launches; len(held) != 1 || held[0].Session != "" || held[0].Placement.Revision != "" {
		t.Fatalf("Dispatch holds launches %+v, want launch 1 with no session and no revision", held)
	}
	p.startsAfterAStop()
}

func (p *pacedLaunchRig) startsAfterAStop() {
	t := p.t
	t.Helper()
	p.waiting(1, staleLaunch.Code)
	p.w.dispatch = newImportingLaunchDispatch(p.dispatch)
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

func newRetiredScratchLaunch(t *testing.T) (*backlogReopenRig, *supervise.Machine, store.SavedTaskLaunch) {
	t.Helper()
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
	return r, m, last
}

func TestScratchDispatchConfirmsALaunchAfterTheOnesItNeverGot(t *testing.T) {
	t.Parallel()
	r, m, last := newRetiredScratchLaunch(t)
	st := r.w.bootStore
	for range 2 {
		next := last.TaskLaunch
		next.Launch++
		reserved, err := st.ReserveTaskLaunch(r.ctx, next, last.TeamRun, last.Claim)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.EndUnstartedTaskLaunch(r.ctx, reserved); err != nil {
			t.Fatal(err)
		}
		last = reserved
	}
	if _, err := st.Pool().Exec(r.ctx, `update task_agent_launches set process_generation = 1 where issue = $1 and launch = 2`, r.issue); err != nil {
		t.Fatal(err)
	}
	r.reconcile("after two launches that Dispatch never got")
	m.Wait()
	snapshot, _ := r.read()
	attempt, _ := taskAttemptOf(snapshot, last.Attempt)
	if held := attempt.Launches; len(held) != 2 || !held[0].Retired || held[1].Number != 4 || held[1].Retired {
		t.Fatalf("Dispatch holds launches %+v, want launch 1 retired and launch 4 confirmed", held)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 2 {
		t.Fatalf("the task's process started %d times, want once more for launch 4", spawns)
	}
}

func TestScratchDispatchEndsALaunchThatItConfirmedWithNoSessionAndNoRevision(t *testing.T) {
	t.Parallel()
	r, m, last := newRetiredScratchLaunch(t)
	next := last.TaskLaunch
	next.Launch++
	reserved, err := r.w.bootStore.ReserveTaskLaunch(r.ctx, next, last.TeamRun, last.Claim)
	if err != nil {
		t.Fatal(err)
	}
	before, slot := r.read()
	attempt, _ := taskAttemptOf(before, reserved.Attempt)
	binding, err := taskLaunchBinding(before, attempt, slot, reserved, taskAgentKey(before, attempt))
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := r.client.ConfirmTaskLaunch(r.ctx, r.issue, reserved.Attempt, reserved.Launch, binding)
	if err != nil || confirmed.Placement == nil || confirmed.Placement.Revision != "" {
		t.Fatalf("Dispatch confirmed launch 2 at %+v, %v; want a placement with no revision", confirmed.Placement, err)
	}
	if err := r.w.bootStore.EndUnstartedTaskLaunch(r.ctx, reserved); err != nil {
		t.Fatal(err)
	}
	r.reconcile("after a launch that Dispatch confirmed and no process served")
	m.Wait()
	snapshot, _ := r.read()
	attempt, _ = taskAttemptOf(snapshot, reserved.Attempt)
	if held := attempt.Launches; len(held) != 3 || !held[0].Retired || !held[1].Retired || held[2].Number != 3 || held[2].Retired {
		t.Fatalf("Dispatch holds launches %+v, want launches 1 and 2 retired and launch 3 confirmed", held)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 2 {
		t.Fatalf("the task's process started %d times, want once more for launch 3", spawns)
	}
}

func TestTheEndOfAKeyedProcessReachesDispatchOnlyForALaunchThatDispatchMayStore(t *testing.T) {
	t.Parallel()
	for name, confirm := range map[string]string{"confirmation refused at a moved readiness": "refused", "confirmation refused for a replaced launch": "replaced",
		"confirmation after the first send": "later", "confirmation throttled": "throttled", "confirmation throttled, then the plan dropped the task": "dropped",
		"confirmation throttled, then the plan dropped the task and added it again": "taken back"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _, last := newRetiredScratchLaunch(t)
			st := r.w.bootStore
			next := last.TaskLaunch
			next.Launch++
			reserved, err := st.ReserveTaskLaunch(r.ctx, next, last.TeamRun, last.Claim)
			if err != nil {
				t.Fatal(err)
			}
			before, slot := r.read()
			attempt, _ := taskAttemptOf(before, reserved.Attempt)
			binding, err := taskLaunchBinding(before, attempt, slot, reserved, taskAgentKey(before, attempt))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(r.ctx, `update task_agent_launches l
				set process_generation = first.process_generation, process_locator = first.process_locator
				from task_agent_launches first
				where l.issue = $1 and l.launch = 2 and first.issue = l.issue and first.attempt = l.attempt and first.launch = 1`, r.issue); err != nil {
				t.Fatal(err)
			}
			held, err := st.ReadTaskLaunch(r.ctx, reserved.TaskLaunch, reserved.TeamRun)
			if err != nil || held.ProcessLocator == nil {
				t.Fatalf("read the launch that holds its keyed process: %+v, %v", held, err)
			}
			switch confirm {
			case "refused":
				moved, sent := binding, slot
				moved.ReadinessRevision = slot.ReadinessRevision + 1
				sent.ReadinessRevision = moved.ReadinessRevision
				_, err := r.w.confirmHeldTaskLaunch(r.ctx, r.client, held, moved)
				if err == nil {
					t.Fatal("Dispatch confirmed the launch at a readiness the slot does not hold")
				}
				if err := r.w.launchRefused(r.ctx, r.client, r.issue, before.Revision, sent, held, err); err != nil {
					t.Fatal(err)
				}
			case "replaced":
				client := laterLaunchDispatch{TaskWorkflowClient: r.client, number: held.Launch + 1}
				_, err := r.w.confirmHeldTaskLaunch(r.ctx, client, held, binding)
				if err == nil {
					t.Fatal("the confirmation of a replaced launch passed")
				}
				if err := r.w.launchRefused(r.ctx, client, r.issue, before.Revision, slot, held, err); err != nil {
					t.Fatal(err)
				}
			case "throttled", "dropped", "taken back":
				_, err := r.w.confirmHeldTaskLaunch(r.ctx, throttledConfirm{r.client}, held, binding)
				if err == nil {
					t.Fatal("the throttled confirmation passed")
				}
				_ = r.w.launchRefused(r.ctx, r.client, r.issue, before.Revision, slot, held, err)
			}
			gone := runtime.Observation{Locator: *held.ProcessLocator, Kind: runtime.Gone, At: time.Now()}
			if err := st.RecordObservedTaskExit(r.ctx, held, gone); err != nil {
				t.Fatal(err)
			}
			row := record.OutboxRow{Kind: record.OutboxKindTaskLaunchExecution}
			if err := st.Pool().QueryRow(r.ctx, `select id, payload from outbox where kind = $1 and payload->'execution'->>'binding_id' = $2`,
				string(record.OutboxKindTaskLaunchExecution), held.BindingID).Scan(&row.ID, &row.Payload); err != nil {
				t.Fatalf("read the queued end of the keyed process: %v", err)
			}
			var client dispatch.Client = r.client
			if confirm == "dropped" || confirm == "taken back" {
				client = droppedTaskDispatch{HTTPClient: r.client, takenBack: confirm == "taken back"}
			}
			runner := &outbox{pool: st.Pool(), records: r.w.records, trees: st, supervisor: r.w.outbox.supervisor, dispatch: client,
				project: r.w.projectID, dispatchProject: r.w.dispatchProject, now: time.Now, log: r.w.log}
			ctx := pg.Worker(r.ctx, pg.ClassOutbox)
			sent := runner.run(ctx, row)
			if confirm == "refused" || confirm == "replaced" || confirm == "dropped" || confirm == "taken back" {
				if sent != nil {
					t.Fatalf("the end of a launch whose confirmation Dispatch refused for good = %v, want it settled unsent", sent)
				}
				if _, err := r.w.confirmHeldTaskLaunch(r.ctx, r.client, held, binding); !errors.Is(err, store.ErrTaskCustodyChanged) {
					t.Fatalf("a later confirmation of the ended launch whose end was settled unsent = %v, want none sent", err)
				}
				snapshot, _ := r.read()
				attempt, _ = taskAttemptOf(snapshot, held.Attempt)
				if slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == held.Launch }) {
					t.Fatalf("Dispatch holds launch %d, whose end the outbox settled unsent: %+v", held.Launch, attempt.Launches)
				}
				return
			}
			if !dispatch.ReportMissing(sent) {
				t.Fatalf("the end before Dispatch confirmed the launch = %v, want RUN_REPORT_NOT_FOUND and the row kept", sent)
			}
			if _, err := r.w.confirmHeldTaskLaunch(r.ctx, r.client, held, binding); err != nil {
				t.Fatal(err)
			}
			if err := runner.run(ctx, row); err != nil {
				t.Fatalf("the end after Dispatch confirmed the launch = %v, want it delivered", err)
			}
			snapshot, _ := r.read()
			attempt, _ = taskAttemptOf(snapshot, held.Attempt)
			at := slices.IndexFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == held.Launch })
			if at < 0 || attempt.Launches[at].EndedAt == nil {
				t.Fatalf("Dispatch holds launches %+v, want launch %d ended", attempt.Launches, held.Launch)
			}
		})
	}
}

type throttledConfirm struct{ dispatch.TaskWorkflowClient }

func (throttledConfirm) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{}, &dispatch.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED"}
}

type droppedTaskDispatch struct {
	*dispatch.HTTPClient
	takenBack bool
}

func (c droppedTaskDispatch) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := c.HTTPClient.WorkflowSnapshot(ctx, issue)
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	for i := range snapshot.Tasks {
		if c.takenBack {
			snapshot.Tasks[i].Attempt = ""
		} else {
			snapshot.Tasks[i].Cancelled = true
		}
	}
	return snapshot, err
}

type laterLaunchDispatch struct {
	dispatch.TaskWorkflowClient
	number uint64
}

func (laterLaunchDispatch) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
}

func (c laterLaunchDispatch) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := c.TaskWorkflowClient.WorkflowSnapshot(ctx, issue)
	for i, attempt := range snapshot.Attempts {
		if len(attempt.Launches) != 0 {
			snapshot.Attempts[i].Launches = append(slices.Clone(attempt.Launches), dispatch.WorkflowLaunch{Number: c.number})
		}
	}
	return snapshot, err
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
