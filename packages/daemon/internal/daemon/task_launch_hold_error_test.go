package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The last check before a task worker starts runs after Dispatch's final confirmation of the launch. What
// holds the start there answers with its own error. Only the project release answers
// runtime.ErrProjectReleased, which the supervisor waits out as the release; a pause of the project, a
// stop of the issue and a store read that fails each keep their own error, so none of them is reported or
// retried as the release.
func TestATaskLaunchHeldAtItsLastCheckAnswersWithTheErrorOfWhatHoldsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		hold     func(context.Context, *store.Store, *workflowRuntime) error
		released bool
		names    string
	}{
		{name: "the project release", released: true, names: runtime.ErrProjectReleased.Error(),
			hold: func(context.Context, *store.Store, *workflowRuntime) error { return nil }},
		{name: "a pause of the project", names: custodyTestIssue + ": " + string(taskWorkPaused),
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
					values ('LEGION', now(), 'operator', 'hold the launch at its last check')`)
				return err
			}},
		{name: "a stop of the issue", names: custodyTestIssue + ": " + string(taskWorkStopped),
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `update issues set stopped_by = 'sami' where key = $1`, custodyTestIssue)
				return err
			}},
		{name: "a store read that fails", names: `"project_pauses" does not exist`,
			hold: func(ctx context.Context, st *store.Store, _ *workflowRuntime) error {
				_, err := st.Pool().Exec(ctx, `alter table project_pauses rename to project_pauses_gone`)
				return err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			client := &holdAtLastConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: r.sup}, releaseMark: &projectRelease{}}
			client.hold = func(ctx context.Context) error {
				if tc.released {
					w.releaseMark.mark()
				}
				return tc.hold(ctx, st, w)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Current: true}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			err = w.launchSelectedTask(ctx, snapshot, slot)
			spawns := len(r.rt.CallsOf("Spawn"))
			if client.confirmations != 2 || spawns != 0 || err == nil || errors.Is(err, runtime.ErrProjectReleased) != tc.released ||
				!strings.Contains(err.Error(), tc.names) {
				t.Fatalf("held at its last check by %s, the launch confirmed %d times, started %d workers and answered %v (the release's error: %t), "+
					"want two confirmations, no worker and an error naming %q that is the release's only for the release (%t)",
					tc.name, client.confirmations, spawns, err, errors.Is(err, runtime.ErrProjectReleased), tc.names, tc.released)
			}
		})
	}
}

type holdAtLastConfirmation struct {
	taskConfirmationTestClient
	hold func(context.Context) error
}

func (c *holdAtLastConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.confirmations == 2 {
		err = c.hold(ctx)
	}
	return confirmed, err
}

// TestAStopBesideAStartEndsTheWorkerOnlyWhereItCameLater writes a stop of the worker at each point of a task start. A stop
// that the daemon still owes holds the start back, and the worker then keeps no number that would spare it that stop. A
// stop that comes after the start took its number has a later number, so it ends the new worker.
func TestAStopBesideAStartEndsTheWorkerOnlyWhereItCameLater(t *testing.T) {
	t.Parallel()
	stepStop := record.SuperviseRequest{Op: "step_stop", Tree: custodyTestIssue, Role: claim.RoleImplementer, Generation: 1}
	issueClose := record.SuperviseRequest{Op: "issue_close", Tree: custodyTestIssue, Role: claim.RoleImplementer, Generation: 1}
	for _, tc := range []struct {
		name string
		at   int
		stop record.SuperviseRequest
		// open keeps the transaction of the stop open until the start waits for it. The same transaction stops the issue.
		open          bool
		confirmations int
		starts        bool
	}{
		{name: "the stop was there before the start", at: 0, stop: stepStop},
		{name: "the stop came while Dispatch confirmed the start", at: 1, stop: stepStop, confirmations: 1},
		{name: "the stop has its number and commits while the start waits for it", at: 1, stop: issueClose, open: true, confirmations: 2},
		{name: "the stop came after the start took its number", at: 2, stop: stepStop, confirmations: 2, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			var row int64
			committed := make(chan error, 1)
			write := func() error {
				stop, err := record.NewOutboxRow(custodyTestIssue, tc.stop, time.Now().UTC())
				if err != nil {
					return err
				}
				wrote := make(chan struct{})
				go func() {
					committed <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						if row, err = record.NewStore().EnqueueID(ctx, tx, stop); err != nil || !tc.open {
							return err
						}
						if _, err := tx.Exec(ctx, `update issues set stopped_by = 'sami' where key = $1`, custodyTestIssue); err != nil {
							return err
						}
						close(wrote)
						if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
							var waits bool
							err = st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database() and `+
								lockwaittest.WaitingOn("advisory")+`)`).Scan(&waits)
							return err != nil || waits
						}) {
							return errors.New("the start never waited for the stop")
						}
						return err
					})
				}()
				if tc.open {
					select {
					case <-wrote:
						return nil
					case err := <-committed:
						return fmt.Errorf("the stop was not written: %w", err)
					}
				}
				return <-committed
			}
			client := &stopAtConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}, at: tc.at, stop: write}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Agent: "implementer", Role: "implementer"}, Current: true}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if tc.at == 0 {
				if err := write(); err != nil {
					t.Fatal(err)
				}
			}

			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil && !errors.Is(err, errTaskLaunchHeld) {
				t.Fatal(err)
			}

			if tc.open {
				if err := testwait.Receive(t, "the commit of the stop", committed); err != nil {
					t.Fatal(err)
				}
			}
			machine, found := r.sup.Machine(claim.Token("legion-legion-legion-209-implementer"))
			var number int64
			if found {
				number = machine.View().Claim.LastStart()
			}
			spawns := len(r.rt.CallsOf("Spawn"))
			if client.confirmations != tc.confirmations || row == 0 || (spawns == 1) != tc.starts || spawns > 1 {
				t.Fatalf("with the stop %d, the launch confirmed %d times and started %d workers, want %d confirmations and a worker: %t",
					row, client.confirmations, spawns, tc.confirmations, tc.starts)
			}
			if number >= row || tc.starts != (number > 0) {
				t.Fatalf("the worker has the number %d beside the stop %d, want one before it where the worker started and none else", number, row)
			}
			if tc.starts {
				return
			}
			if _, err := st.Pool().Exec(ctx, `with carried as (delete from outbox where id = $1) update issues set stopped_by = '' where key = $2`, row, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			client.at = -1
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}
			machine, _ = r.sup.Machine(claim.Token("legion-legion-legion-209-implementer"))
			if spawns := len(r.rt.CallsOf("Spawn")); spawns != 1 || machine.View().Claim.LastStart() <= row {
				t.Fatalf("after the stop was carried out, %d workers started with the number %d, want one with a number after the stop's %d",
					spawns, machine.View().Claim.LastStart(), row)
			}
		})
	}
}

type stopAtConfirmation struct {
	taskConfirmationTestClient
	at   int
	stop func() error
}

func (c *stopAtConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil && c.confirmations == c.at {
		err = c.stop()
	}
	return confirmed, err
}
