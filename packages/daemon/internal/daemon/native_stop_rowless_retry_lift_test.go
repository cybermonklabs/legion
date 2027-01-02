package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A retry with no outbox start row (supervise.RequestRetry with Row 0, which no person or controller asked: the
// daemon's own retry, as the controller keeper sends it) is asked now, after the stop, and lifts the stop
// (RequestRetry.Row; spec R36). The lift must reach the store, not only the machine's claim: the claim store keeps
// the greater of its stored mark and a claim write's (store.RecordClaimStartStop), so a lift made only in the
// machine's claim is undone by the next claim write, which keeps the stored mark. The test stops the root
// architect after a start row was queued, so the stored mark is that row; sends the rowless retry; and wants the
// launch made and the stop gone from the claim and from the store. Then the daemon ends the lifted session, a
// claim write from the lifted claim, and the stop must not come back in the store or in the machine's claim.
func TestARowlessRetryAfterAStopAtAnOutboxRowLiftsTheStoredStop(t *testing.T) {
	t.Parallel()
	for _, by := range []supervise.Asker{supervise.AskedByOperator, supervise.AskedByController} {
		t.Run(string(by), func(t *testing.T) {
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
			nativeStopBy(by)(t, m, c.Token)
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
				t.Fatalf("after the %s's stop %s stands %s with stop mark %d at last start row %d and stores mark %d at last start row %d; "+
					"want it queued with the mark holding at the start row %d or past it, in the claim and in the store",
					by, c.Token, stopped.State, stopped.StoppedStartRow, stopped.LastStartRow, storedStop.StoppedStartRow, storedStop.LastStartRow, queued[0].ID)
			}

			before := nativeStopLaunchesOf(r, c.Token)
			if err := m.Handle(t.Context(), supervise.RequestRetry{Claim: c.Token}); err != nil {
				t.Fatalf("the rowless retry of %s after the %s's stop: %v", c.Token, by, err)
			}
			nativeStopTurn(r, m)
			lifted := m.Claim()
			stored, found, err := r.st.ReadClaim(t.Context(), c.Token)
			if err != nil || !found {
				t.Fatalf("read the lifted claim %s: found %t, %v", c.Token, found, err)
			}
			if launched := nativeStopLaunchesOf(r, c.Token) - before; launched == 0 || lifted.State == supervise.StateQueued ||
				lifted.StopHolds() || stored.StopHolds() {
				t.Fatalf("after the rowless retry of the %s's stop at row %d, %s was launched %d times and stands %s with stop mark %d at last start row %d, "+
					"and the store holds mark %d at last start row %d; want a launch and the mark lifted in the claim and in the store",
					by, storedStop.StoppedStartRow, c.Token, launched, lifted.State, lifted.StoppedStartRow, lifted.LastStartRow,
					stored.StoppedStartRow, stored.LastStartRow)
			}

			// The daemon's end of the lifted session is a claim write, which keeps the greater of the stored mark and
			// the claim's: a lift that left the stored mark would bring the stop back here.
			nativeStopDaemonEnd(t, m, c.Token)
			m.Wait()
			ended := m.Claim()
			saved, found, err := r.st.ReadClaim(t.Context(), c.Token)
			if err != nil || !found {
				t.Fatalf("read the ended claim %s: found %t, %v", c.Token, found, err)
			}
			if ended.State != supervise.StateQueued || ended.StopHolds() || saved.StopHolds() {
				t.Fatalf("after the daemon's end of the session the rowless retry started, %s stands %s with stop mark %d at last start row %d "+
					"and the store holds mark %d at last start row %d; want it queued with the stop of row %d gone from the claim and the store",
					c.Token, ended.State, ended.StoppedStartRow, ended.LastStartRow, saved.StoppedStartRow, saved.LastStartRow, storedStop.StoppedStartRow)
			}
		})
	}
}
