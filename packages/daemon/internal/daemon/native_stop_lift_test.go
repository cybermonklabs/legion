package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A start written after a person's or the controller's stop lifts the stop mark: an asked retry, an asked fresh
// session, a reopen (admission starts the root it promoted from the queue) or a new task (the workflow enters a
// task for the architect and sends its start). Each row first shows the mark holding (a message starts nothing),
// then the lift starting the architect, then the mark gone: after the daemon ends the lifted session, a message
// starts the architect again as it starts any root architect whose session ended.
func TestAStartWrittenAfterTheStopLiftsTheStopMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		by   supervise.Asker
		lift func(t *testing.T, r *priorityWakeRig, m *supervise.Machine, c supervise.Claim)
	}{
		{name: "the operator's asked retry", by: supervise.AskedByOperator, lift: nativeStopAskedRetry(supervise.AskedByOperator)},
		{name: "the controller's asked retry", by: supervise.AskedByController, lift: nativeStopAskedRetry(supervise.AskedByController)},
		{name: "the operator's fresh session", by: supervise.AskedByOperator, lift: nativeStopFreshSession},
		{name: "a reopen: admission starts the root it promoted from the queue", by: supervise.AskedByOperator, lift: nativeStopReopen},
		{name: "a new task: the workflow enters a task for the architect and sends its start", by: supervise.AskedByController, lift: nativeStopNewTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, m, stopped := nativeStopFencedRootArchitect(t, nativeStopBy(tc.by))
			if !stopped.StopHolds() {
				t.Fatalf("after the stop %s holds the stop mark %d at last start row %d, want the mark holding",
					stopped.Token, stopped.StoppedStartRow, stopped.LastStartRow)
			}
			nativeStopReport(t, r, stopped, intake.ListenerWakeRole)
			nativeStopWantStarts(t, r, m, stopped, false, "a message before the lift")

			before := nativeStopLaunchesOf(r, stopped.Token)
			tc.lift(t, r, m, stopped)
			nativeStopTurn(r, m)
			lifted := m.Claim()
			if launched := nativeStopLaunchesOf(r, stopped.Token) - before; launched == 0 || lifted.State == supervise.StateQueued || lifted.StopHolds() {
				t.Fatalf("after %s, %s was launched %d times, stands %s and holds the stop mark %d at last start row %d; "+
					"want a launch and the mark lifted", tc.name, stopped.Token, launched, lifted.State, lifted.StoppedStartRow, lifted.LastStartRow)
			}

			nativeStopDaemonEnd(t, m, stopped.Token)
			m.Wait()
			ended := m.Claim()
			var storedMark, storedLast int64
			if err := r.pool.QueryRow(t.Context(), `select stopped_start_row, last_start_row from claims where token = $1`,
				string(ended.Token)).Scan(&storedMark, &storedLast); err != nil {
				t.Fatalf("read the stored stop mark of %s: %v", ended.Token, err)
			}
			if stored := (supervise.Claim{StoppedStartRow: storedMark, LastStartRow: storedLast}); ended.State != supervise.StateQueued || stored.StopHolds() {
				t.Fatalf("after the daemon's end of the lifted session %s is %s and stores the stop mark %d at last start row %d, want queued with the mark lifted",
					stopped.Token, ended.State, storedMark, storedLast)
			}
			if ended.Session == "" {
				// A fresh session the daemon ended before its agent registered has no session for a message to wake.
				return
			}
			nativeStopReportAs(t, r, ended, intake.ListenerWakeRole, "report-native-stop-after-the-lift")
			nativeStopWantStarts(t, r, m, ended, true, "a message after the lift and the daemon's end")
		})
	}
}

// A start row queued before a person's or the controller's stop does not start the stopped claim when it runs
// after the stop (spec R36: "No older queued start, wait or retry starts stopped work"). The control is the
// same row run after the daemon ended the session without a stop: that one starts the architect.
func TestAStartQueuedBeforeTheStopDoesNotStartTheStoppedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    nativeStopEnd
		starts bool
	}{
		{name: "the operator's stop", end: nativeStopBy(supervise.AskedByOperator)},
		{name: "the controller's stop", end: nativeStopBy(supervise.AskedByController)},
		{name: "control: the daemon ended its session", end: nativeStopDaemonEnd, starts: true},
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
				t.Fatalf("the new task queued %d architect start rows for %s, want 1", len(queued), c.Token)
			}
			tc.end(t, m, c.Token)
			m.Wait()
			if ended := m.Claim(); ended.State != supervise.StateQueued || ended.Locator != nil {
				t.Fatalf("after the end %s is %s with locator %+v, want queued with no process", c.Token, ended.State, ended.Locator)
			}
			before := nativeStopLaunchesOf(r, c.Token)
			nativeStopRun(t, r, queued)
			nativeStopTurn(r, m)
			after := m.Claim()
			launched := nativeStopLaunchesOf(r, c.Token) - before
			if !tc.starts {
				if launched != 0 || after.State != supervise.StateQueued || !after.StopHolds() {
					t.Fatalf("after the start row %d queued before the stop ran, %s was launched %d times, stands %s and holds the stop mark %d at last start row %d; "+
						"want no launch, the claim queued and the mark holding (R36)", queued[0].ID, c.Token, launched, after.State, after.StoppedStartRow, after.LastStartRow)
				}
				return
			}
			if launched == 0 || after.State == supervise.StateQueued {
				t.Fatalf("control: after the start row %d ran, %s was launched %d times and stands %s; want a launch: the check must see a start when one comes",
					queued[0].ID, c.Token, launched, after.State)
			}
		})
	}
}

// nativeStopFencedRig is the priority wake rig with the daemon's outbox stop row and the store's lift of a stop
// wired (Deps.StopRow, Deps.LiftStop), as openSupervision wires them.
func nativeStopFencedRig(t *testing.T) *priorityWakeRig {
	t.Helper()
	r := newPriorityWakeRig(t)
	r.sup.deps.StopRow = outboxStopRow(r.st)
	r.sup.deps.LiftStop = r.st.LiftClaimStop
	return r
}

func nativeStopSeedRootArchitect(t *testing.T, r *priorityWakeRig) (supervise.Claim, *supervise.Machine) {
	t.Helper()
	c := r.seedRole(supervise.StateIdle, claim.RoleArchitect)
	if !claim.IsTreeRoot(c.Issue, c.Tree) || c.Locator == nil {
		t.Fatalf("the seeded architect %s of %s is not its tree's root architect with a process (locator %+v)", c.Token, c.Issue, c.Locator)
	}
	m, ok := r.sup.Machine(c.Token)
	if !ok {
		t.Fatalf("no machine supervises %s", c.Token)
	}
	return c, m
}

// nativeStopFencedRootArchitect seeds an idle root architect in the fenced rig and ends it with end.
func nativeStopFencedRootArchitect(t *testing.T, end nativeStopEnd) (*priorityWakeRig, *supervise.Machine, supervise.Claim) {
	t.Helper()
	r := nativeStopFencedRig(t)
	c, m := nativeStopSeedRootArchitect(t, r)
	end(t, m, c.Token)
	m.Wait()
	ended := m.Claim()
	if ended.State != supervise.StateQueued || ended.Session == "" || ended.Locator != nil {
		t.Fatalf("after the end %s is %s on session %q with locator %+v, want queued with its session kept and no process",
			c.Token, ended.State, ended.Session, ended.Locator)
	}
	return r, m, ended
}

func nativeStopAskedRetry(by supervise.Asker) func(*testing.T, *priorityWakeRig, *supervise.Machine, supervise.Claim) {
	return func(t *testing.T, _ *priorityWakeRig, m *supervise.Machine, c supervise.Claim) {
		t.Helper()
		if err := m.Handle(t.Context(), supervise.RequestAskedRetry{Claim: c.Token, By: by}); err != nil {
			t.Fatalf("the %s's asked retry of %s: %v", by, c.Token, err)
		}
	}
}

func nativeStopFreshSession(t *testing.T, _ *priorityWakeRig, m *supervise.Machine, c supervise.Claim) {
	t.Helper()
	if err := m.Handle(t.Context(), supervise.RequestFreshSession{Claim: c.Token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("the operator's fresh session of %s: %v", c.Token, err)
	}
}

func nativeStopReopen(t *testing.T, r *priorityWakeRig, _ *supervise.Machine, c supervise.Claim) {
	t.Helper()
	engine := nativeStopEngine(t, r)
	nativeStopWrite(t, r, c, func(ctx context.Context, tx pgx.Tx, root record.Issue) error {
		return engine.StartPromotedArchitect(ctx, tx, root)
	})
	nativeStopRunQueued(t, r, c)
}

func nativeStopNewTask(t *testing.T, r *priorityWakeRig, _ *supervise.Machine, c supervise.Claim) {
	t.Helper()
	engine := nativeStopEngine(t, r)
	nativeStopWrite(t, r, c, func(ctx context.Context, tx pgx.Tx, root record.Issue) error {
		entry, err := engine.EnterArchitect(ctx, tx, root, "Plan the change the person asked for after the stop.", nil)
		if err != nil {
			return err
		}
		return engine.SendArchitectStart(ctx, tx, root, record.PhaseRow{Entry: entry})
	})
	nativeStopRunQueued(t, r, c)
}

func nativeStopWrite(t *testing.T, r *priorityWakeRig, c supervise.Claim, write func(context.Context, pgx.Tx, record.Issue) error) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, c.Issue)
		if err != nil || root == nil {
			t.Fatalf("read the root %s: %v", c.Issue, err)
		}
		return write(ctx, tx, *root)
	}); err != nil {
		t.Fatalf("write the start of %s: %v", c.Token, err)
	}
}

func nativeStopRunQueued(t *testing.T, r *priorityWakeRig, c supervise.Claim) {
	t.Helper()
	rows := nativeStopArchitectStarts(t, r, c.Issue)
	if len(rows) != 1 {
		t.Fatalf("the lift queued %d architect start rows for %s (rows %v), want 1", len(rows), c.Token, nativeStopRowIDs(rows))
	}
	nativeStopRun(t, r, rows)
}

// stopEnded says that a start's run is done because a stop of its claim ended it.
func stopEnded(err error) bool {
	var done *finishedWith
	return errors.As(err, &done) && done.stopped != ""
}

// nativeStopRun runs each row as the outbox does and then deletes it, as the outbox finishes a row it ran.
func nativeStopRun(t *testing.T, r *priorityWakeRig, rows []record.OutboxRow) {
	t.Helper()
	for _, row := range rows {
		if err := r.runner.execute(t.Context(), row); err != nil && !stopEnded(err) {
			t.Fatalf("execute the start row %d: %v", row.ID, err)
		}
		if _, err := r.pool.Exec(t.Context(), `delete from outbox where id = $1`, row.ID); err != nil {
			t.Fatalf("finish the start row %d: %v", row.ID, err)
		}
	}
}

// nativeStopTurn lets the wake pacing turn, as nativeStopWantStarts does, and waits for the machine.
func nativeStopTurn(r *priorityWakeRig, m *supervise.Machine) {
	for range 3 {
		if !r.clock.fireNext() {
			break
		}
	}
	m.Wait()
}

// nativeStopReportAs applies the listener's report of a message to c's role or session under its own event ID,
// as nativeStopReport does: a second report under nativeStopReport's ID would be the same event, applied once.
func nativeStopReportAs(t *testing.T, r *priorityWakeRig, c supervise.Claim, kind, eventID string) {
	t.Helper()
	session, role := "", string(c.Token)
	if kind == intake.ListenerWakeAgent {
		session, role = c.Session, ""
	}
	if _, err := intake.ApplyFact(t.Context(), r.pool, "listener", eventID, intake.ListenerWake{
		Kind: kind, Session: session, Role: role, At: r.clock.Now(), Report: eventID,
	}, nativeStopEngine(t, r)); err != nil {
		t.Fatalf("apply the listener's report %s for %s: %v", eventID, c.Token, err)
	}
	fence := make(chan struct{})
	r.sup.drained(c.Token, fence)
	testwait.Receive(t, "supervision to drain the listener report", fence)
}
