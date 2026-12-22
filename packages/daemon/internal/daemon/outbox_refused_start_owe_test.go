package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// refusedStartRig is the core-owed implementer start of newOneStartRig, run by the outbox the daemon
// builds over the workflow core's runtime (coreRuntime, newOutbox), on a supervisor over the real
// claim store, so the launch gate reads the stored claim, the plan task and the issue (admitTry).
// boundary, where set, runs once, when the start's spawn spec is built: after the outbox's own fence
// and StartedBy, and before the launch gate's read.
type refusedStartRig struct {
	oneStartRig
	st       *store.Store
	sup      *supervisor
	rt       *fake.Runtime
	out      *outbox
	start    wholeStartRow
	owed     core.EffectID
	task     string
	place    record.TaskPlace
	boundary func(ctx context.Context) error
	// stopped is the answer of an operator's stop the boundary sent, nil where it sent none.
	stopped chan error
}

func newRefusedStartRig(t *testing.T) *refusedStartRig {
	t.Helper()
	ctx := t.Context()
	r := &refusedStartRig{oneStartRig: newOneStartRig(t)}
	r.start = theOneStartRow(t, r.pool, r.issue.Key)
	decoded, err := record.DecodeOutboxPayload(r.start.row)
	request, ok := decoded.(record.SuperviseRequest)
	if err != nil || !ok || request.OwedEffect == 0 || request.Entry == 0 || request.PlanTask == "" || request.Role != claim.RoleImplementer {
		t.Fatalf("the start the core owed is %+v (%v), want a named implementer start with an owed effect and an entry: the case's own premise", decoded, err)
	}
	r.owed, r.task = core.EffectID(request.OwedEffect), request.PlanTask
	records := record.NewStore()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := records.RunOfEntry(ctx, tx, r.issue.Key, request.Generation, r.token, request.Role, request.Entry)
		if err != nil || !found || run.Mark != record.RunOpen {
			return fmt.Errorf("read the open run of the owed start: found %t, mark %q, error %v", found, run.Mark, err)
		}
		r.place = record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	st := openOutboxStore(t, r.pool)
	r.st = st
	openTree(t, r.pool, "LEGION", r.issue.Tree)
	holdSlot(t, r.pool, r.issue.Key)
	w := coreRuntime(t, r.pool, r.engine)
	dir := t.TempDir()
	r.rt = fake.NewRuntime()
	r.sup = newSupervisor(ctx, st, "legion", "LEGION", dir, quietLogger())
	t.Cleanup(r.sup.stop)
	r.sup.deps = supervise.Deps{
		Runtime: r.rt, Conns: fake.NewConns(), Store: st, Clock: &hourClock{}, Log: quietLogger(),
		StepStands: w.stepStands, LeftWorkflow: record.OutOfWorkflow,
		Limits: supervise.Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second,
			Probe: 5 * time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0),
		Specs: finalTaskFenceSpecs{base: recordSpecs{read: w.recordedIssue}, after: func(ctx context.Context, _ supervise.Claim) error {
			boundary := r.boundary
			r.boundary = nil
			if boundary == nil {
				return nil
			}
			return boundary(ctx)
		}},
	}
	r.out = w.newOutbox(nil, r.sup, st, nil, false)
	r.out.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
		return workspace.Workspace{Dir: dir, Bookmark: "legion/" + r.issue.Key}, nil
	}}
	return r
}

// stillOwed is whether the workflow core still holds effect as an owe of the rig's issue.
func (r *refusedStartRig) stillOwed(t *testing.T, effect core.EffectID) bool {
	t.Helper()
	var found bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from core_effects where core = $1 and subject = $2 and id = $3)`,
		workflowcore.Name, r.issue.Key, int64(effect)).Scan(&found); err != nil {
		t.Fatalf("read whether effect %d is still owed: %v", effect, err)
	}
	return found
}

// told is how many times the outbox told the core that effect's start is done with (core_events
// under workflowcore.DeliveredKey).
func (r *refusedStartRig) told(t *testing.T, effect core.EffectID) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from core_events where core = $1 and subject = $2 and key = $3`,
		workflowcore.Name, r.issue.Key, workflowcore.DeliveredKey(effect)).Scan(&n); err != nil {
		t.Fatalf("count the reports of effect %d: %v", effect, err)
	}
	return n
}

// launches is how many processes the runtime was asked to start.
func (r *refusedStartRig) launches() int {
	return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
}

// run executes row as the outbox's lane does and waits for the claim's machine to settle.
func (r *refusedStartRig) run(t *testing.T, row record.OutboxRow) {
	t.Helper()
	if err := r.out.execute(t.Context(), row); err != nil {
		t.Fatalf("run start row %d: %v", row.ID, err)
	}
	if machine, found := r.sup.Machine(r.token); found {
		machine.Wait()
	}
}

// setTaskState writes the plan task's state, as the workflow's stop of the task and its start again
// leave it (plan_tasks.state, which the launch gate's eligibility reads).
func (r *refusedStartRig) setTaskState(ctx context.Context, state record.TaskState) error {
	tag, err := r.pool.Exec(ctx, `update plan_tasks set state = $4 where issue = $1 and generation = $2 and task = $3`,
		r.issue.Key, int64(r.issue.Generation), r.task, string(state))
	if err == nil && tag.RowsAffected() != 1 {
		err = fmt.Errorf("set the state of task %s of %s: %d rows, want 1", r.task, r.issue.Key, tag.RowsAffected())
	}
	return err
}

// startAgain has the engine start the same task's step at the same place again, in a fact of its
// own, as a move's start does (workflow.Engine.StartStep, with no owed obligation): the engine holds
// the start for the fact's settle, which hands it to the workflow core with the start whole on its
// carrier (giveStarts, CoreEvents.Start). A core that still owes the refused start makes nothing of
// it ("already owed"), and nothing is queued; one whose owe was closed owes the start again, and its
// carrier queues the start's row.
func (r *refusedStartRig) startAgain(t *testing.T) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = r.engine.OpenFact(ctx)
		issue, err := records.Issue(ctx, tx, r.issue.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: found %t, error %v", r.issue.Key, issue != nil, err)
		}
		started, err := r.engine.StartStep(ctx, tx, *issue, r.task, claim.RoleImplementer, record.PhaseRow{}, issue.Phase, false,
			"the task starts again", record.ObligationRef{}, 0, time.Time{})
		if err != nil {
			return err
		}
		if !started {
			return fmt.Errorf("the engine started no step of task %s", r.task)
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the step of task %s again: %v", r.task, err)
	}
}

// newerStart is the start row the core's second owe queued, found false where it queued none: a
// start of the issue that carries an owed effect other than the first one's.
func (r *refusedStartRig) newerStart(t *testing.T) (record.OutboxRow, core.EffectID, bool) {
	t.Helper()
	var row record.OutboxRow
	var payload []byte
	var owed int64
	err := r.pool.QueryRow(t.Context(), `select id, payload, coalesce((payload->>'owedEffect')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and coalesce((payload->>'owedEffect')::bigint, 0) not in (0, $2)
		order by id desc limit 1`, r.issue.Key, int64(r.owed)).Scan(&row.ID, &payload, &owed)
	if errors.Is(err, pgx.ErrNoRows) {
		return record.OutboxRow{}, 0, false
	}
	if err != nil {
		t.Fatalf("read the start row of the core's second owe of task %s: %v", r.task, err)
	}
	row.Issue, row.Kind, row.Payload, row.NextAt = r.issue.Key, record.OutboxKindSupervise, json.RawMessage(payload), time.Now()
	return row, core.EffectID(owed), true
}

// A start of a task the workflow core owed reaches its claim, and the claim refuses it before it is
// given its task: the launch gate finds the task stopped, an operator's stop cuts the launch short
// at its boundary, or StartedBy finds the start already ended by a stop. The outbox finishes the row
// unrun, and so it must tell the core it is done with the start (owedRowDropped), as every other
// unrun finish does: the core's owe leaves only by that report, and a task_stopped is no withdrawal.
// An owe left open answers a later start of the same task at that place, role and claim "already
// owed", which loses it; closed, that start is decided again and launches.
//
// The negative control is the three refused returns put back to `return nil`: the core keeps
// owing the start, the reports stay at zero and the start made again queues nothing (the core's
// record.StartNothing).
// The positive control is the live start, which launches once and is reported once, as before.
func TestAStartRefusedAtItsLaunchBoundarySettlesTheCoresOwe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before prepares the claim before the row runs.
		before func(t *testing.T, r *refusedStartRig)
		// boundary runs where the start's spawn spec is built, after StartedBy and before the gate.
		boundary func(t *testing.T, r *refusedStartRig) func(ctx context.Context) error
		// restart puts the task back to work before its start is handed to the core again.
		restart bool
		refused bool
	}{
		{name: "the task is stopped before the launch gate reads it", refused: true, restart: true,
			boundary: func(t *testing.T, r *refusedStartRig) func(ctx context.Context) error {
				return func(ctx context.Context) error { return r.setTaskState(ctx, record.TaskStopped) }
			}},
		{name: "an operator's stop cuts the launch short at its boundary", refused: true,
			boundary: func(t *testing.T, r *refusedStartRig) func(ctx context.Context) error {
				return func(starting context.Context) error {
					machine, found := r.sup.Machine(r.token)
					if !found {
						return fmt.Errorf("no machine for %s at its launch", r.token)
					}
					r.stopped = make(chan error, 1)
					go func() {
						r.stopped <- machine.Handle(context.Background(), supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
					}()
					testwait.Eventually(t, "the operator's stop to cut the start in flight", func() bool { return starting.Err() != nil })
					return nil
				}
			}},
		{name: "a stop already ended the start when StartedBy records it", refused: true,
			before: func(t *testing.T, r *refusedStartRig) {
				if _, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree,
					Issue: r.issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
					LastStartRow: r.start.row.ID, StoppedStartRow: r.start.row.ID}, ""); err != nil {
					t.Fatalf("create the claim a stop of this start ended: %v", err)
				}
			}},
		{name: "the control: a live start launches and is reported once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRefusedStartRig(t)
			if !r.stillOwed(t, r.owed) || r.told(t, r.owed) != 0 {
				t.Fatalf("before the row runs the core owes effect %d: %t, with %d reports; want owed and unreported: the case's own premise",
					r.owed, r.stillOwed(t, r.owed), r.told(t, r.owed))
			}
			if tc.before != nil {
				tc.before(t, r)
			}
			if tc.boundary != nil {
				r.boundary = tc.boundary(t, r)
			}

			r.run(t, r.start.row)

			if r.boundary != nil {
				t.Fatalf("the start's spawn spec was never built, so the boundary never ran: the case's own premise")
			}
			if r.stopped != nil {
				if err := testwait.Receive(t, "the operator's stop to end the claim's session", r.stopped); err != nil {
					t.Fatalf("the operator's stop: %v", err)
				}
			}
			if told := r.told(t, r.owed); told != 1 || r.stillOwed(t, r.owed) {
				t.Errorf("after the row the core was told %d times of effect %d and still owes it: %t; want told once and owed no more",
					told, r.owed, r.stillOwed(t, r.owed))
			}
			if !tc.refused {
				got, found, err := r.st.ReadClaim(t.Context(), r.token)
				if r.launches() != 1 || err != nil || !found || got.Pending == nil ||
					got.Pending.ID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, r.start.row.ID) {
					t.Fatalf("the live start: %d launches, claim %+v (found %t, error %v); want one launch holding row %d's task",
						r.launches(), got, found, err, r.start.row.ID)
				}
				return
			}
			if n := r.launches(); n != 0 {
				t.Fatalf("the refused start asked the runtime for %d processes, want none", n)
			}

			if tc.restart {
				if err := r.setTaskState(t.Context(), record.TaskRunning); err != nil {
					t.Fatal(err)
				}
			}
			r.startAgain(t)
			again, owed, found := r.newerStart(t)
			if !found {
				t.Fatalf("the start of task %s made again queued no start the core owes: the core made nothing of it, so it still holds the refused start's owe",
					r.task)
			}
			r.run(t, again)
			if n := r.launches(); n != 1 {
				t.Fatalf("the start the core owed again asked the runtime for %d processes, want one", n)
			}
			if told := r.told(t, owed); told != 1 || r.stillOwed(t, owed) {
				t.Errorf("the start owed again was reported %d times and is still owed: %t; want reported once", told, r.stillOwed(t, owed))
			}
		})
	}
}
