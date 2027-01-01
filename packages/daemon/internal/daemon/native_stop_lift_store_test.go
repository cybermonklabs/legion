package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A lift of a stop whose mark is an outbox row holds in the store. The claim store keeps the greater of its
// stored mark and a claim write's, so that a save from a snapshot older than a stop does not lower it
// (store.RecordClaimStartStop); a lift therefore lowers the mark with a write of its own. Each row stops the root
// architect after a start row was queued, so its mark is that row (positive, not the -1 of a claim with no row),
// lifts it, and wants the launch made and the claim the store holds without the stop. Then a stop the workflow
// records after the lift, which the machine has not read, must hold across the machine's next save.
func TestALiftOfAStopAtAnOutboxRowHoldsInTheStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		by   supervise.Asker
		lift func(t *testing.T, r *priorityWakeRig, m *supervise.Machine, c supervise.Claim)
	}{
		{name: "the operator's asked retry", by: supervise.AskedByOperator, lift: nativeStopAskedRetry(supervise.AskedByOperator)},
		{name: "the controller's asked retry", by: supervise.AskedByController, lift: nativeStopAskedRetry(supervise.AskedByController)},
		{name: "the operator's fresh session", by: supervise.AskedByOperator, lift: nativeStopFreshSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := nativeStopFencedRig(t)
			c, m := nativeStopSeedRootArchitect(t, r)
			engine := nativeStopEngine(t, r)
			nativeStopWrite(t, r, c, func(ctx context.Context, tx pgx.Tx, root record.Issue) error {
				entry, err := engine.EnterArchitect(ctx, tx, root, "Plan the change the person asked for before the stop.", nil)
				if err != nil {
					return err
				}
				return engine.SendArchitectStart(ctx, tx, root, record.PhaseRow{Entry: entry})
			})
			queued := nativeStopArchitectStarts(t, r, c.Issue)
			if len(queued) != 1 {
				t.Fatalf("the task queued %d architect start rows for %s, want 1", len(queued), c.Token)
			}
			nativeStopBy(tc.by)(t, m, c.Token)
			m.Wait()
			// The row queued before the stop runs as the outbox runs it and starts nothing (R36).
			nativeStopRun(t, r, queued)
			nativeStopTurn(r, m)
			stopped := m.Claim()
			storedStop, found, err := r.st.ReadClaim(t.Context(), c.Token)
			if err != nil || !found {
				t.Fatalf("read the stopped claim %s: found %t, %v", c.Token, found, err)
			}
			if stopped.State != supervise.StateQueued || !stopped.StopHolds() || stopped.StoppedStartRow < queued[0].ID ||
				!storedStop.StopHolds() || storedStop.StoppedStartRow < queued[0].ID {
				t.Fatalf("after the stop %s stands %s with stop mark %d at last start row %d and stores mark %d at last start row %d; "+
					"want it queued with the mark holding at the start row %d or past it",
					c.Token, stopped.State, stopped.StoppedStartRow, stopped.LastStartRow, storedStop.StoppedStartRow, storedStop.LastStartRow, queued[0].ID)
			}

			before := nativeStopLaunchesOf(r, c.Token)
			tc.lift(t, r, m, stopped)
			nativeStopTurn(r, m)
			lifted := m.Claim()
			stored, found, err := r.st.ReadClaim(t.Context(), c.Token)
			if err != nil || !found {
				t.Fatalf("read the lifted claim %s: found %t, %v", c.Token, found, err)
			}
			if launched := nativeStopLaunchesOf(r, c.Token) - before; launched == 0 || lifted.State == supervise.StateQueued ||
				lifted.StopHolds() || stored.StopHolds() {
				t.Fatalf("after %s of the stop at row %d, %s was launched %d times and stands %s with stop mark %d at last start row %d, "+
					"and the store holds mark %d at last start row %d; want a launch and the mark lifted in the claim and in the store",
					tc.name, storedStop.StoppedStartRow, c.Token, launched, lifted.State, lifted.StoppedStartRow, lifted.LastStartRow,
					stored.StoppedStartRow, stored.LastStartRow)
			}

			// A stop the workflow records after the lift, past every row so far, while the machine still holds its
			// lifted snapshot: the machine's next save must not lower it.
			newer := max(stored.LastStartRow, storedStop.StoppedStartRow) + 1
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return store.RecordClaimStartStop(ctx, tx, c.Token, newer)
			}); err != nil {
				t.Fatalf("record the workflow's stop row %d for %s: %v", newer, c.Token, err)
			}
			nativeStopDaemonEnd(t, m, c.Token)
			m.Wait()
			saved, found, err := r.st.ReadClaim(t.Context(), c.Token)
			if err != nil || !found || saved.StoppedStartRow != newer {
				t.Fatalf("after a save from the snapshot the machine held before the workflow's stop row %d, %s stores mark %d (found %t, err %v); want %d",
					newer, c.Token, saved.StoppedStartRow, found, err, newer)
			}
		})
	}
}
