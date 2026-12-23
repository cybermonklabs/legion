package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Model an upgrade with an older daemon's queued reassertion and the observed Dispatch status.
// The new daemon must not be asked to create that set-back.
func heldSetBackWorld(t *testing.T, held *outboxHold, names []string) (*personHandoverRig, pendingRun, scratchEvent) {
	t.Helper()
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) {
		o.holdOutbox = held.holds
		o.dropConsumedEvent = func(fact intake.Fact) bool {
			move, ok := fact.(intake.DispatchIssue)
			return ok && move.ActorSession != "" && move.Status == "retro"
		}
	}
	r.boot()
	// The record of what the daemon writes to the outbox (writtenNotices, which pendingEnded reads)
	// starts before any issue of the proof exists, and stays on the database across a boot.
	recordOutboxWrites(t, r.pool)
	run := r.pendingWorld(names, pendingOptions{place: ancestorLive})
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, true, phase.Admitted)
	r.dispatchRowsDone(run.root.Key)
	r.dispatchRowsDone(run.parent.Key)

	held.hold(run.parent.Key, record.OutboxKindDispatchStatus)
	r.patch(run.parent.Key, asSession, map[string]any{"status": "retro"})
	retro := r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" && e.Actor.Kind == "session" })
	r.applied(retro)
	records := record.NewStore()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set dispatch_status = 'retro', last_dispatch_seq = $2 where key = $1`,
			run.parent.Key, retro.Seq); err != nil {
			return err
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: run.parent.Key, Project: r.cfg.Project, Seq: retro.Seq,
			Status: record.Carry("retro"), Applied: true}); err != nil {
			return err
		}
		row, err := record.NewOutboxRow(run.parent.Key, record.ReassertStatusWrite("in_progress", "retro", retro.Seq), time.Now())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("seed the previously queued set-back: %v", err)
	}
	if setBacks := r.setBacksAt(run.parent.Key, retro.Seq); len(setBacks) != 1 || setBacks[0].ObservedStatus != "retro" {
		t.Fatalf("the held set-backs of %s at seq %d = %+v, want the seeded set-back over retro", run.parent.Key, retro.Seq, setBacks)
	}
	r.dispatchRowsDone(run.root.Key)
	r.stillPending(run, "the session's retro of "+run.parent.Key)
	return r, run, retro
}

// setBacksAt is every set-back (record.ReassertStatusRow) of key still in the outbox that undoes
// the write at seq.
func (r *personHandoverRig) setBacksAt(key string, seq int64) []record.StatusWrite {
	r.t.Helper()
	var setBacks []record.StatusWrite
	for _, write := range r.statusRows(key) {
		if write.Kind == record.ReassertStatusRow && write.ObservedSeq == seq {
			setBacks = append(setBacks, write)
		}
	}
	return setBacks
}

// stillPending fails the proof unless run's root still waits on its request after what, as the
// daemon's state serves the step.
func (r *personHandoverRig) stillPending(run pendingRun, what string) {
	r.t.Helper()
	state, body := settled(r.t, r.d, "answer its state", func(api.State) bool { return true })
	if step := stepOf(state, run.root.Key); step.Status != api.GatedStepPendingOnBasis {
		r.t.Fatalf("the spec step of %s after %s = %+v, want it still waiting on %s\nstate %s", run.root.Key, what, step, run.ask, body)
	}
}

// A person's retro of P, after the person moved P back from a session's retro the daemon sets
// back, ends R's wait on P's request at the retro's own event, while P's status lane still holds
// the set-back: the person's in_progress is a status change after the session's write, so it
// retires the set-back in its own transaction (workflow's retireSupersededSetBacks), and the
// person's retro then finds no set-back over retro. The end needs no seed: R's seeds are held
// before the retro, and none is queued once the wait has ended. The retired set-back is gone before
// P's status lane is released, so it never writes over the person's retro.
//
// The restart case stops the daemon once the set-back is queued, has the person make both moves
// while no daemon runs, and boots with P's status lane still held. The boot applies the events the
// stream kept, whatever its listing recorded of P first: once the person's retro is applied, the
// set-back is gone, before P's status lane runs, and R's wait then ends across the restart. R's
// seed lane is not held here, so this case does not say whether the retro's event or a seed of the
// boot ends the wait; the running case proves the end at the event, with no seed.
//
//nolint:paralleltest // the scratch-Dispatch rig holds its boot (1 min), Dispatch's readiness (2 min) and each reply (10 s) to fixed spans, which rigs beside it can push it past.
func TestAPersonsRetroAfterAHeldSessionSetBackEndsTheWait(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		held := &outboxHold{}
		r, run, retro := heldSetBackWorld(t, held, []string{"Harbour crane anemometer", "Port logistics refit"})

		r.setStatus(run.parent.Key, "in_progress")
		r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "in_progress" && e.Actor.Kind == "user" }))
		if setBacks := r.setBacksAt(run.parent.Key, retro.Seq); len(setBacks) != 0 {
			t.Fatalf("the set-backs of %s observed at seq %d after the person's in_progress = %+v, want none: the person's change supersedes them", run.parent.Key, retro.Seq, setBacks)
		}
		r.stillPending(run, "the person's in_progress of "+run.parent.Key)

		held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
		r.setStatus(run.parent.Key, "retro")
		r.pendingEnded(run.basisRun, run.ask, "", true, phase.Admitted)
		if seeds := r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed); seeds != 0 {
			t.Fatalf("the outbox holds %d pending-basis seeds of %s once the person's retro ended its wait, want none: the end at the event needs no seed", seeds, run.root.Key)
		}

		for _, write := range r.statusRows(run.parent.Key) {
			if write.Kind == record.ReassertStatusRow {
				t.Fatalf("the outbox holds the set-back %+v of %s as its status lane is released, want none: nothing may write the status the session's retro was set back to over the person's retro", write, run.parent.Key)
			}
		}
		held.release(run.parent.Key)
		held.release(run.root.Key)
		r.dispatchRowsDone(run.parent.Key)
		t.Logf("the person's retro of %s ended the wait of %s at its event with the set-back of seq %d retired by the person's in_progress; Dispatch shows %s %s once its status lane ran",
			run.parent.Key, run.root.Key, retro.Seq, run.parent.Key, r.issue(run.parent.Key).Status)
	})

	t.Run("restart", func(t *testing.T) {
		held := &outboxHold{}
		r, run, retro := heldSetBackWorld(t, held, []string{"Glacier melt gauge", "Alpine hydrology survey"})
		r.d.stop()
		r.setStatus(run.parent.Key, "in_progress")
		r.setStatus(run.parent.Key, "retro")
		rebindHeldPorts(t, &r.cfg)
		r.boot()

		r.applied(r.newestEvent(run.parent.Key, "issue.updated", func(e scratchEvent) bool { return e.status() == "retro" && e.Actor.Kind == "user" }))
		if setBacks := r.setBacksAt(run.parent.Key, retro.Seq); len(setBacks) != 0 {
			t.Fatalf("the set-backs of %s observed at seq %d after the boot applied the person's moves = %+v, want none, before its status lane runs", run.parent.Key, retro.Seq, setBacks)
		}
		r.pendingEnded(run.basisRun, run.ask, "", true, phase.Admitted)

		held.release(run.parent.Key)
		r.dispatchRowsDone(run.parent.Key)
		t.Logf("after the restart the person's retro of %s ended the wait of %s, the set-back of seq %d retired before %s's status lane ran; Dispatch shows %s %s",
			run.parent.Key, run.root.Key, retro.Seq, run.parent.Key, run.parent.Key, r.issue(run.parent.Key).Status)
	})
}
