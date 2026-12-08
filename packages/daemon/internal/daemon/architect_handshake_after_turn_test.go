package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// The state carries the handshake between the daemon and a root's architect: beside the two entry
// numbers, the time the task of that entry was first queued and the time the architect confirmed
// it (dispatch://INFRA-2614, R6). The absence of both times is what marks a root of the release
// before this one, whose migration gives the claim the two numbers and no times (R8), and the live
// reading of R9 reads both times once the architect has acted on its task.
//
// An architect acts in the turn that confirmed its task, and that turn ends. So the two times
// outlast the turn: a root whose architect took its first task and ended its turn still stands at
// admitted with its two entries level, and its state still says when that task was queued and
// when the architect took it. Without them it reads exactly as a root of the release before this
// one, and as a root that was queued nothing.
//
// They outlast the root's move past admitted too. A real architect requests approval and
// registers its gate in that first turn, so the root then waits on a person, and after the
// approval it stands in planning. The times are the architect's handshake for the root's current
// generation, and they stay on the root through those phases, read as the architect's
// (dispatch://INFRA-2614/comment/03dd9487-b44d-4508-bc0e-268fe951b17e, and k5 of the
// Verification document at version 10).
//
// The path is main's own: admission queues the start, the outbox runner launches the architect on
// it, the agent comes up and is prompted the task, and the turn that task starts runs and ends.
// The two later phases are written onto the root's record, as the gate's registration and its
// approval would leave it.
func TestTheArchitectHandshakeOutlastsTheTurnThatConfirmedIt(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	if prompts := r.prompts(); len(prompts) != 1 {
		t.Fatalf("the architect was prompted %#v, want its one start task", prompts)
	}
	machine := r.machine()
	pending := machine.Claim().Pending
	if pending == nil {
		t.Fatal("the architect holds no task after its start, so this test proves nothing")
	}

	// The turn the task's prompt starts confirms it, and the state shows both times while it runs.
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token, DeliveryID: pending.ID}); err != nil {
		t.Fatalf("start the architect's turn: %v", err)
	}
	r.waitMachine()
	during := r.rootView()
	if during.EntryQueuedAt == nil || during.EntryConfirmedAt == nil {
		t.Fatalf("the state during the architect's turn carries entryQueuedAt %v and entryConfirmedAt %v, want both: "+
			"this is the handshake the test holds past the turn", during.EntryQueuedAt, during.EntryConfirmedAt)
	}

	// The turn ends, and the prompt's result retires the task the claim held.
	for _, ev := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true},
	} {
		if err := machine.Handle(r.ctx, ev); err != nil {
			t.Fatalf("handle %T for the architect: %v", ev, err)
		}
	}
	r.waitMachine()
	if held := machine.Claim().Pending; held != nil {
		t.Fatalf("the architect holds %#v after the turn its task ran, want the task retired", held)
	}

	after := r.rootView()
	if after.Phase != phase.Admitted || after.PhaseEntry != 1 || after.GivenEntry != 1 {
		t.Fatalf("the root after its architect's turn = phase %s, entry %d, given %d; want admitted with both entries at 1",
			after.Phase, after.PhaseEntry, after.GivenEntry)
	}
	if after.EntryQueuedAt == nil || after.EntryConfirmedAt == nil ||
		!after.EntryQueuedAt.Equal(*during.EntryQueuedAt) || !after.EntryConfirmedAt.Equal(*during.EntryConfirmedAt) {
		t.Errorf("the state after the architect's turn ended carries entryQueuedAt %v and entryConfirmedAt %v, want the %s and %s "+
			"the turn left: with neither, a root this release served reads as a root of the release before it (R8), "+
			"and nothing is left for the live reading of R9", after.EntryQueuedAt, after.EntryConfirmedAt,
			during.EntryQueuedAt, during.EntryConfirmedAt)
	}

	for _, moved := range []struct {
		to      phase.Phase
		waiting *record.Awaiting
	}{
		{phase.AwaitingPerson, &record.Awaiting{GateVersion: 1, Artifact: "artifact-root", Since: record.EventMark{Seq: r.nextSeq()}}},
		{phase.Planning, nil},
	} {
		root := r.issue()
		root.Phase, root.Awaiting = moved.to, moved.waiting
		r.put(root)
		view := r.rootView()
		if view.Phase != moved.to {
			t.Fatalf("the root reads phase %s, want the %s this step wrote", view.Phase, moved.to)
		}
		if view.EntryQueuedAt == nil || view.EntryConfirmedAt == nil ||
			!view.EntryQueuedAt.Equal(*during.EntryQueuedAt) || !view.EntryConfirmedAt.Equal(*during.EntryConfirmedAt) {
			t.Errorf("the state of the root in %s carries entryQueuedAt %v and entryConfirmedAt %v, want the architect's %s and %s: "+
				"the handshake is the root's for its generation, whatever phase it stands in", moved.to,
				view.EntryQueuedAt, view.EntryConfirmedAt, during.EntryQueuedAt, during.EntryConfirmedAt)
		}
	}
}

// rootView is the rig's root as the state projects it now, from the record and the architect's
// claim as the supervisor holds it.
func (r *mainPathRig) rootView() api.Issue {
	r.t.Helper()
	var state api.State
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		state, err = projection.Project(r.ctx, projection.Inputs{
			Tx: tx, Store: r.records, Project: mainPathProject, Steps: config.DesignGateRootIssues.Steps(),
			Claims: []supervise.Claim{r.machine().Claim()}, Now: time.Now().UTC(),
		})
		return err
	}); err != nil {
		r.t.Fatalf("project the state: %v", err)
	}
	view, known := state.Issues[r.key]
	if !known {
		r.t.Fatalf("%s is in no issue of the projected state", r.key)
	}
	return view
}
