package workflowcore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// waitForAgent writes the rig's task waiting for its step's agent, as the core's wait leaves it.
func waitForAgent(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `update plan_tasks set step_wait = 'agent', step_wait_since = now() where issue = $1`, issueKey)
	return err
}

// stopRigTask stops the rig's task for cause through the record (record.Store.StopTask).
func stopRigTask(cause record.StopCause) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
		if err != nil {
			return err
		}
		return records.StopTask(ctx, tx, id, "stopped while it waited for its agent", cause)
	}
}

// The core's held task waits for nothing: a task stopped while it waited for its agent loads held,
// for the exact cause of its stop, with no wait. The stop through the record ends the wait; a stop
// an earlier release wrote by plain SQL, which names no cause and leaves the wait, loads unknown and
// still waits for nothing. The control is the owner's stop, which loads as the owner's.
func TestALostRoleStopLoadsHeldForItsLostRoleWaitingForNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stop  func(context.Context, pgx.Tx) error
		cause string
	}{
		{"lost role", stopRigTask(record.StopLostRole), workflow.StopLostRole},
		{"unknown, the stop of an earlier release that kept the wait", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = 'stopped by an earlier release' where issue = $1`, issueKey)
			return err
		}, workflow.StopUnknown},
		{"control: the owner's stop", stopRigTask(record.StopOwner), workflow.StopOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.write(waitForAgent)
			if got := r.load(workflow.Event{}).Tasks[0]; got.State != workflow.TaskRunning || got.Wait != workflow.WaitAgent {
				t.Fatalf("the task before its stop reads %s waiting for %q, want running waiting for its agent: the case proves nothing", got.State, got.Wait)
			}
			r.write(tc.stop)
			if got := r.load(workflow.Event{}).Tasks[0]; got.State != workflow.TaskHeld || got.StopCause != tc.cause || got.Wait != "" {
				t.Fatalf("the stopped task reads %s for %q waiting for %q, want %s for %q waiting for nothing", got.State, got.StopCause, got.Wait,
					workflow.TaskHeld, tc.cause)
			}
		})
	}
}

// A task stopped at its step holds no agent: the loaded state's running steps (RunningAgents) name
// no task stopped there, for any cause. The control is the same task before its stop, which is one.
func TestALoadedLostRoleStopIsNoOccupant(t *testing.T) {
	t.Parallel()
	occupies := func(s workflow.State) bool {
		return slices.ContainsFunc(s.RunningAgents, func(o workflow.AgentOccupant) bool { return o.Task == "default" })
	}
	for _, cause := range []record.StopCause{record.StopLostRole, record.StopOwner} {
		t.Run(string(cause), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			if before := r.load(workflow.Event{}); !before.RunningAgentsKnown || !occupies(before) {
				t.Fatalf("the running task is no occupant (%+v, known %t): the case proves nothing", before.RunningAgents, before.RunningAgentsKnown)
			}
			r.write(stopRigTask(cause))
			if after := r.load(workflow.Event{}); !after.RunningAgentsKnown || occupies(after) {
				t.Fatalf("the task stopped for %s reads as an occupant (%+v, known %t), want none", cause, after.RunningAgents, after.RunningAgentsKnown)
			}
		})
	}
}

// The loader reads a stop as known only where its cause is one a writer records and was written with
// the stop's episode; every other stored shape loads StopUnknown, never another string. The table's
// check refuses those shapes, so the test drops it in its private database to write them; the
// control is a cause written with its episode, which loads as written.
func TestAStoredInvalidStopCauseLoadsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, write, cause string }{
		{"a cause no writer records", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'escalated',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1`, workflow.StopUnknown},
		{"the word unknown stored", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'unknown',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1`, workflow.StopUnknown},
		{"a known cause whose stamp is not its episode", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'lost_role',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1; update plan_tasks set stop_cause_stamp = stop_episode + 1 where issue = $1`,
			workflow.StopUnknown},
		{"an empty cause", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = '' where issue = $1`, workflow.StopUnknown},
		{"control: a known cause with its episode", `update plan_tasks set state = 'stopped', stopped_reason = 'stopped', stop_cause = 'lost_role',
			stop_cause_stamp = nextval('plan_tasks_stop_episode_seq') where issue = $1`, workflow.StopLostRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `alter table plan_tasks drop constraint plan_tasks_stop_cause_check`); err != nil {
					return err
				}
				for _, statement := range splitStatements(tc.write) {
					if _, err := tx.Exec(ctx, statement, issueKey); err != nil {
						return err
					}
				}
				return nil
			})
			if got := r.load(workflow.Event{}).Tasks[0]; got.State != workflow.TaskHeld || got.StopCause != tc.cause {
				t.Fatalf("the stored stop reads %s for %q, want %s for %q", got.State, got.StopCause, workflow.TaskHeld, tc.cause)
			}
		})
	}
}

// splitStatements is each statement of a ';'-separated SQL text, so one parameter list serves each.
func splitStatements(sql string) []string {
	var statements []string
	start := 0
	for i := 0; i <= len(sql); i++ {
		if i == len(sql) || sql[i] == ';' {
			if statement := sql[start:i]; len(statement) > 0 {
				statements = append(statements, statement)
			}
			start = i + 1
		}
	}
	return statements
}
