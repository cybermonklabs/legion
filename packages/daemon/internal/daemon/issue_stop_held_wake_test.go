package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A person's answer wakes the child's architect from its wait, and the wake is queued before the
// root's stop and held until its time comes after it. It takes no work when it is released after the
// stop, after a daemon restart that follows it, or after the root's resume and the child's own todo,
// with or without that restart. After a restart, the first-work receipt of the restored claim is
// refused too.
func TestAWaitWakeHeldBeforeAStopTakesNoWorkAcrossARestartAndTheResume(t *testing.T) {
	t.Parallel()
	type wakeCase struct {
		name            string
		restart, resume bool
		fenced          bool
	}
	var cases []wakeCase
	for _, tc := range []struct {
		name            string
		restart, resume bool
		// control runs the case again with the stop's fence removed. The stopped root's linger also
		// holds a wake released before the resume, so only the resumed cases have one.
		control bool
	}{
		{name: "released after the stop"},
		{name: "released after a restart that follows the stop", restart: true},
		{name: "released after the root's resume and the child's todo", resume: true, control: true},
		{name: "released after a restart, the root's resume and the child's todo", restart: true, resume: true, control: true},
	} {
		cases = append(cases, wakeCase{name: tc.name, restart: tc.restart, resume: tc.resume, fenced: true})
		if tc.control {
			cases = append(cases, wakeCase{name: "control: " + tc.name + ", the stop's fence removed", restart: tc.restart, resume: tc.resume})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			token := mustClaimToken(t, doorChild, claim.RoleArchitect)
			rig.personMoves("release", childAt("todo", 5), doorRootArchitect)
			rig.drain()
			rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
			people, wake := answeredPersonWait(doorChild, "ses-child-architect")
			held := rig.holdWake(wake)

			stopTheRootForOldStart(rig)
			rig.drain()
			if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued || got.Session != "ses-child-architect" {
				t.Fatalf("the child's architect after the stop = %s with session %q, want it queued with its session kept", got.State, got.Session)
			}
			if !tc.fenced {
				var fence int64
				if err := rig.pool.QueryRow(rig.ctx, `select stopped_start_row from claims where token = $1`, string(token)).Scan(&fence); err != nil || fence <= held.ID {
					t.Fatalf("the fence of the child's architect after the stop = %d, %v; want the stop's release row, after the held wake %d", fence, err, held.ID)
				}
				// Before the restart, so the claim the restarted daemon restores holds no stop mark either.
				if _, err := rig.pool.Exec(rig.ctx, `update claims set stopped_start_row = 0 where token = $1`, string(token)); err != nil {
					t.Fatalf("remove the fence: %v", err)
				}
			}
			if tc.restart {
				rig.restart()
			}
			if tc.resume {
				resumeTheRootForOldStart(rig)
				setTheChildToTodo(rig)
				// The child's todo opened a new generation, which alone drops the held wake. A wake of
				// the new generation in the held row's place leaves the stop's fence to hold it.
				rig.rewriteWake(held, wake, readIssue(t, rig.pool, doorChild).GenerationOf("start", claim.RoleArchitect))
			}

			if tc.restart {
				if takes := rig.receiptTakesWork(token); takes == tc.fenced {
					t.Fatalf("the first-work receipt of the stopped child's architect takes work: %t; want %t", takes, !tc.fenced)
				}
			}
			rig.people = map[string]*dispatch.WorkflowPeople{doorChild: people}
			called := len(rig.rt.Calls())
			rig.release(held)
			if launched := len(launchesSince(rig.rt, token, called)) != 0; launched == tc.fenced {
				t.Fatalf("the wake held from before the stop launched the child's architect: %t; want %t", launched, !tc.fenced)
			}
			if tc.fenced {
				if got := rig.machine(doorChild, claim.RoleArchitect).Claim(); got.State != supervise.StateQueued {
					t.Fatalf("the child's architect after the held wake = %s, want it still queued", got.State)
				}
			}
		})
	}
}

// answeredPersonWait answers a person wait of issue's architect that a person has answered, as
// Dispatch's workflow read holds it, and the identity of the wake the daemon queues for it.
func answeredPersonWait(issue, session string) (*dispatch.WorkflowPeople, string) {
	link := "dispatch://" + issue + "/ask/ask-1"
	w := dispatch.WorkflowWait{ID: "wait-1", AskID: "ask-1", AskRevision: 1, Link: link, Current: true,
		Declared: &dispatch.WorkflowPeopleSource{EventID: 7001, Sequence: 1, Actor: dispatch.Actor{Kind: "session", ID: session}},
		Answered: &dispatch.WorkflowPeopleSource{EventID: 7002, Sequence: 2, Actor: dispatch.Actor{Kind: "user", ID: "smoke"}}}
	ask := dispatch.WorkflowAsk{ID: "ask-1", Link: link, Revision: 1, State: "answered"}
	return &dispatch.WorkflowPeople{Asks: []dispatch.WorkflowAsk{ask}, Waits: []dispatch.WorkflowWait{w}},
		personWait{WorkflowWait: w, kind: "answer", source: 7002}.deliveryID()
}

// holdWake queues the wake of the child's architect for the person wait wake, due an hour from now,
// so that the rig's drains leave it queued.
func (r *childArchitectRig) holdWake(wake string) record.OutboxRow {
	r.t.Helper()
	row, err := record.NewOutboxRow(doorChild, r.wakeOf(wake, readIssue(r.t, r.pool, doorChild).GenerationOf("start", claim.RoleArchitect)), time.Now().Add(time.Hour))
	if err != nil {
		r.t.Fatalf("build the wake: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row.ID, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue the wake: %v", err)
	}
	return row
}

func (r *childArchitectRig) wakeOf(wake string, generation uint64) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect, Generation: generation, WaitID: wake,
		Task: "Your wait ended by answer. Continue the work."}
}

func (r *childArchitectRig) rewriteWake(held record.OutboxRow, wake string, generation uint64) {
	r.t.Helper()
	row, err := record.NewOutboxRow(doorChild, r.wakeOf(wake, generation), time.Now())
	if err != nil {
		r.t.Fatalf("build the wake of generation %d: %v", generation, err)
	}
	if _, err := r.pool.Exec(r.ctx, `update outbox set payload = $2::jsonb where id = $1`, held.ID, string(row.Payload)); err != nil {
		r.t.Fatalf("rewrite the held wake %d: %v", held.ID, err)
	}
}

// release makes the held row due and runs it as the outbox runs a due row, and fails unless the run
// finished it.
func (r *childArchitectRig) release(held record.OutboxRow) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where id = $1`, held.ID); err != nil {
		r.t.Fatalf("make the held row %d due: %v", held.ID, err)
	}
	if err := r.runner.runRow(r.ctx, held); err != nil {
		r.t.Fatalf("run the held row %d: %v", held.ID, err)
	}
	for _, m := range r.sup.supervised() {
		testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
	}
	var left bool
	if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from outbox where id = $1)`, held.ID).Scan(&left); err != nil || left {
		r.t.Fatalf("the held row %d remains after its run: %t, error %v; want it finished", held.ID, left, err)
	}
}

// restart stops the rig's supervisor and boots another from the claims the store holds, as a
// daemon restart does. The runtime's processes outlive the daemon.
func (r *childArchitectRig) restart() {
	r.t.Helper()
	stored, err := snapshotClaims(r.ctx, r.st, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	deps, durable := r.sup.deps, r.sup.durableState
	r.sup.stop()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	sup.deps, sup.store = deps, r.st
	sup.OnDurableState(durable)
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.sup, r.runner.supervisor = sup, sup
}

// receiptTakesWork asks the check that an agent's first-work receipt passes (workHeld, as StartTask
// asks it, on the claim the supervisor holds and the issue's stop in the store) whether the child's
// architect may take work now.
func (r *childArchitectRig) receiptTakesWork(token claim.Token) bool {
	r.t.Helper()
	work := &workflowRuntime{bootStore: r.st, projectID: "legion", dispatchProject: "LEGION"}
	answer, held := (&taskwayRuns{}).workHeld(r.ctx, r.sup.claimView, work.taskWorkHold, token, doorChild, "receipt")
	if held && answer.State != shimwire.StartTaskNone {
		r.t.Fatalf("the receipt of the child's architect = %s (%s), want it refused or free", answer.State, answer.Reason)
	}
	return !held
}
