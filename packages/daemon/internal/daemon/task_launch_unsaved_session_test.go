package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	turnTaskLast        = "last"
	turnTaskLastAttempt = "a3f0c6de-58b1-4c07-9d1b-2e6f8a7b9c10"
)

// TestADaemonThatEndedBeforeItSavedASessionGivesTheAgentItsLaterTasks: Dispatch confirms a task for the session of a
// running agent, and the daemon ends before it saves that. The agent works on in its turn, and its task gets its report
// while the daemon is down or after it runs again. Once Dispatch has the report, the daemon saves the session of that
// launch, and it gives the agent its next task.
func TestADaemonThatEndedBeforeItSavedASessionGivesTheAgentItsLaterTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		unsaved  string
		reported bool
	}{
		{name: "the process is not saved, and the task has its report", unsaved: "new.process_generation <> old.process_generation", reported: true},
		{name: "the session is not saved, and the task has its report", unsaved: "new.session <> old.session", reported: true},
		{name: "the session is not saved, and the task gets its report later in the turn", unsaved: "new.session <> old.session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, claim.RoleImplementer, true)
			r.startsTurn("turn-1")
			process, calls := r.machine.Claim(), r.processCalls()
			r.firstReported(report.Accepted)
			r.nextBecomesCurrent(nil)
			if _, err := r.st.Pool().Exec(t.Context(), `create function the_daemon_ends() returns trigger language plpgsql as $$
				begin raise exception 'the daemon ends here'; end $$;
				create trigger the_daemon_ends before update on task_agent_launches for each row when (`+tc.unsaved+`) execute function the_daemon_ends()`); err != nil {
				t.Fatal(err)
			}
			if err := r.w.readAffectedTaskIssue(t.Context(), custodyTestIssue); err == nil {
				t.Fatal("the look at the issue saved all that the daemon was to lose")
			}
			confirmed := r.boundInDispatch(1)
			if left := r.next(); confirmed.Session != process.Session || confirmed.BindingID != left.BindingID || left.Session != "" {
				t.Fatalf("the daemon ended with the launch %+v, and Dispatch has %+v, want it confirmed for the session %s and not saved", left, confirmed, process.Session)
			}
			r.shuts()
			if _, err := r.st.Pool().Exec(t.Context(), `drop function the_daemon_ends() cascade`); err != nil {
				t.Fatal(err)
			}

			reports := func() {
				r.board.change(func(shown *dispatch.WorkflowSnapshot) {
					shown.Attempts[1].Report = &report.Receipt{ID: "report-of-next", Issue: custodyTestIssue, Run: custodyTestAttempt,
						Launch: confirmed.Number, Session: confirmed.Session, Status: report.Accepted}
					shown.Tasks[1].LaunchReady = false
				})
			}
			if tc.reported {
				reports()
			}
			r.restarts()
			r.says("turn-1")
			r.looks()
			if !tc.reported {
				reports()
				r.looks()
			}
			r.wantNextBound("when the daemon runs again and Dispatch has the report", process)

			team := r.takes(turnTaskLast, turnTaskLastAttempt)
			r.board.change(func(shown *dispatch.WorkflowSnapshot) {
				definition := r.definition(turnTaskLast)
				shown.Plan = &dispatch.WorkflowPlan{ID: shown.Plan.ID, Source: shown.Plan.Source, Tasks: append(shown.Plan.Tasks[:2:2], definition)}
				shown.Tasks = append(shown.Tasks, dispatch.WorkflowTaskSlot{ID: turnTaskLast, Key: turnTaskLast, Role: definition.Role, TeamRun: team,
					Attempt: turnTaskLastAttempt, LaunchReady: true, ReadinessRevision: 6})
				shown.Attempts = append(shown.Attempts, dispatch.WorkflowAttempt{ID: turnTaskLastAttempt, TaskKey: turnTaskLast, TeamRun: team,
					Current: true, Definition: definition})
			})
			r.looks()
			last, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, turnTaskLast, turnTaskLastAttempt)
			if err != nil || last.Session != process.Session || last.ProcessGeneration != process.Generation || last.EndedAt != nil {
				t.Fatalf("the agent's later task has the launch %+v, %v, want it bound to the session %s and its process %d", last, err, process.Session, process.Generation)
			}
			r.wantNextBound("beside the later task", process)
			if got := r.processCalls(); len(got) != len(calls) {
				t.Fatalf("the runtime was asked for %v, want nothing after %v", got, calls)
			}
		})
	}
}

// TestASessionOfAnotherReservationIsNotSaved: Dispatch bound the number of the launch to another reservation than the
// daemon's. The session and the report of that one say nothing of the daemon's launch.
func TestASessionOfAnotherReservationIsNotSaved(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, true)
	team := r.takes(turnTaskNext, custodyTestAttempt)
	launch, err := r.st.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: turnTaskNext, Attempt: custodyTestAttempt, Launch: 1}, team, r.worker)
	if err != nil {
		t.Fatal(err)
	}
	shown := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: turnTaskNext, TeamRun: team, Current: true,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, BindingID: turnTaskLastAttempt, Session: r.first.Session}},
		Report:   &report.Receipt{ID: "report-of-next", Issue: custodyTestIssue, Run: custodyTestAttempt, Launch: 1, Session: r.first.Session, Status: report.Accepted}}}}
	if err := r.w.settleTaskDeliveries(t.Context(), shown); err != nil {
		t.Fatal(err)
	}
	if left := r.next(); left.BindingID != launch.BindingID || left.Session != "" || left.ProcessGeneration != 0 || left.Settled {
		t.Fatalf("the daemon's launch is %+v, want it as it was reserved", left)
	}
	shown.Attempts[0].Launches[0].BindingID = launch.BindingID
	if err := r.w.settleTaskDeliveries(t.Context(), shown); err != nil {
		t.Fatal(err)
	}
	if saved := r.next(); saved.Session != r.first.Session || saved.ProcessGeneration != r.first.ProcessGeneration || saved.ProcessLocator == nil || !saved.Settled {
		t.Fatalf("the daemon's launch is %+v, want the session %s of its own reservation and its process", saved, r.first.Session)
	}
}

// TestASavedSessionWithoutAProcessBindsNone: the agent's process ended before the daemon saved the session of its launch.
// The launch gets its session and no process, so nothing waits for the end of a process that the daemon does not know.
func TestASavedSessionWithoutAProcessBindsNone(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, true)
	team := r.takes(turnTaskNext, custodyTestAttempt)
	launch, err := r.st.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: turnTaskNext, Attempt: custodyTestAttempt, Launch: 1}, team, r.worker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(t.Context(), `update claims set locator = null where token = $1`, r.worker); err != nil {
		t.Fatal(err)
	}
	if err := r.w.settleTaskDeliveries(t.Context(), dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{
		{ID: custodyTestAttempt, TaskKey: turnTaskNext, TeamRun: team, Current: true,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, BindingID: launch.BindingID, Session: r.first.Session}},
			Report:   &report.Receipt{ID: "report-of-next", Issue: custodyTestIssue, Run: custodyTestAttempt, Launch: 1, Session: r.first.Session, Status: report.Accepted}}}}); err != nil {
		t.Fatal(err)
	}
	if saved := r.next(); saved.Session != r.first.Session || saved.ProcessGeneration != 0 || saved.ProcessLocator != nil || !saved.Settled {
		t.Fatalf("the launch is %+v, want the session %s and no process", saved, r.first.Session)
	}
}

func (r *turnTaskRig) boundInDispatch(attempt int) dispatch.WorkflowLaunch {
	r.t.Helper()
	shown, err := r.board.WorkflowSnapshot(r.t.Context(), custodyTestIssue)
	if err != nil {
		r.t.Fatal(err)
	}
	launches := shown.Attempts[attempt].Launches
	if len(launches) != 1 {
		r.t.Fatalf("Dispatch has the launches %+v, want one", launches)
	}
	return launches[0]
}
