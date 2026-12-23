package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// it, the agent comes up and is published the task, and the turn its take opens runs and ends.
func TestTheArchitectHandshakeOutlastsTheTurnThatConfirmedIt(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	if tasks := tasksOf(r.sup).to(r.token); len(tasks) != 1 {
		t.Fatalf("the architect was published %#v, want its one start task", tasks)
	}
	machine := r.machine()
	pending := machine.Claim().Pending
	if pending == nil {
		t.Fatal("the architect holds no task after its start, so this test proves nothing")
	}

	// The agent's take of the task's card opens its turn and confirms it, and the state shows both
	// times while it runs.
	if err := machine.Handle(r.ctx, supervise.StreamCardTaken{Claim: r.token, EventID: tasksOf(r.sup).eventOf(pending.ID)}); err != nil {
		t.Fatalf("take the architect's task: %v", err)
	}
	r.waitMachine()
	during := r.rootView()
	if during.EntryQueuedAt == nil || during.EntryConfirmedAt == nil {
		t.Fatalf("the state during the architect's turn carries entryQueuedAt %v and entryConfirmedAt %v, want both: "+
			"this is the handshake the test holds past the turn", during.EntryQueuedAt, during.EntryConfirmedAt)
	}

	// The turn runs, the model answers, and the turn's end retires the task the claim held.
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		workedAnswered(r.token, generation),
		supervise.StreamTurnEnd{Claim: r.token},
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
