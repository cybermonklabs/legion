package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/jackc/pgx/v5"
)

func TestADecisionToldInATurnWhoseConfirmationFailedIsToldAgain(t *testing.T) {
	t.Parallel()
	t.Run("readmitted after the window", func(t *testing.T) {
		t.Parallel()
		turn := toldInATurnWhoseConfirmationIsRefused(t)
		r := turn.rig
		turn.repairAfterTheWindow(t)

		r.readmit()
		var task string
		err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			task, _, err = r.engine.ParkedDecisionTask(r.ctx, tx, r.root)
			return err
		})
		if err != nil {
			t.Fatalf("compose the next start's task: %v", err)
		}
		if !strings.Contains(task, turn.ref) {
			t.Fatalf("the root's next start task %q does not name %s; the turn's confirmation write was refused, so nothing recorded "+
				"that the architect was told, and the decision must be told again rather than lost (kept now: %s)",
				task, turn.ref, keptRefs(keptDecisions(t, r.pool, r.records, heldTaskRoot)))
		}
	})

	t.Run("readmitted inside the window", func(t *testing.T) {
		t.Parallel()
		turn := toldInATurnWhoseConfirmationIsRefused(t)
		r := turn.rig

		r.readmit()
		first := r.enqueueStart()
		kept := keptDecisions(t, r.pool, r.records, heldTaskRoot)
		if len(kept) != 1 || kept[0].Ref != turn.ref || kept[0].HeldBy.Delivery != turn.sent {
			t.Fatalf("the root keeps %+v inside the window, want %s held by the unconfirmed task %s", kept, turn.ref, turn.sent)
		}
		if starts := startRequestsOf(t, r.pool, heldTaskRoot); len(starts) != 1 || strings.Contains(starts[0].Task, turn.ref) {
			t.Fatalf("the starts queued inside the window = %+v, want one that does not name %s, which the unconfirmed task holds", starts, turn.ref)
		}

		turn.repairAfterTheWindow(t)
		second := r.enqueueStart()
		starts := startRequestsOf(t, r.pool, heldTaskRoot)
		if len(starts) != 2 || !strings.Contains(starts[1].Task, turn.ref) {
			t.Fatalf("the starts of generation %d = %+v, want the second, composed once the repair retired the unconfirmed task, naming %s "+
				"(kept now: %s)", r.root.Generation, starts, turn.ref, keptRefs(keptDecisions(t, r.pool, r.records, heldTaskRoot)))
		}

		r.runRow(first)
		r.runRow(second)
		prompts := r.conn.Prompts()
		if len(prompts) != 2 || !strings.Contains(prompts[1].Message, turn.ref) {
			t.Fatalf("the architect was prompted %#v, want a second prompt, the generation's second start, naming %s", prompts, turn.ref)
		}
	})
}

type refusedConfirmationTurn struct {
	rig     *heldTaskRig
	clock   *heldClock
	machine *supervise.Machine
	ref     string
	sent    string
}

func toldInATurnWhoseConfirmationIsRefused(t *testing.T) refusedConfirmationTurn {
	t.Helper()
	clock := &heldClock{at: time.Now()}
	r := newHeldTaskRig(t, func(r *heldTaskRig) { r.sup.deps.Clock = clock })
	ref := "dispatch://" + heldTaskRoot + "/ask/ask-told"
	keepDecision(t, r.pool, r.records, heldTaskRoot, ref, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	r.runRow(r.enqueueStart())
	prompts := r.conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, ref) {
		t.Fatalf("the architect was prompted %#v, want the start's task naming %s", prompts, ref)
	}

	for _, statement := range []string{
		`create function refuse_the_tell() returns trigger language plpgsql as $$
			begin raise exception 'the confirmation''s write did not commit'; end $$`,
		`create trigger refuse_the_tell before delete on parked_decisions for each row execute function refuse_the_tell()`,
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("make the confirmation's write fail: %v", err)
		}
	}
	machine, _ := r.sup.Machine(r.token)
	sent := machine.Claim().Pending.ID
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: sent, AgentInvoked: true},
	} {
		_ = machine.Handle(r.ctx, ev)
		testwait.Returns(t, "the architect's machine's decisions in flight to end", machine.Wait)
	}
	for _, statement := range []string{
		"drop trigger refuse_the_tell on parked_decisions",
		"drop function refuse_the_tell()",
	} {
		if _, err := r.pool.Exec(r.ctx, statement); err != nil {
			t.Fatalf("let the store take writes again: %v", err)
		}
	}
	return refusedConfirmationTurn{rig: r, clock: clock, machine: machine, ref: ref, sent: sent}
}

func (turn refusedConfirmationTurn) repairAfterTheWindow(t *testing.T) {
	t.Helper()
	r := turn.rig
	turn.clock.advance(r.sup.deps.Timeouts.Probe)
	if err := turn.machine.Handle(r.ctx, aliveObservation(turn.machine)); err != nil {
		t.Fatalf("observe the architect's process after the window: %v", err)
	}
	testwait.Returns(t, "the architect's machine's decisions in flight to end", turn.machine.Wait)
}
