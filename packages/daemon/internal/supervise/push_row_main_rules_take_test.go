package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A push row (Number == 0) stays on main's push path for its whole life, on a claim whose plugin
// takes tasks too, so each test here drives one of main's rules over such a row and holds the
// claim to main's outcome. The take model keeps only the claim's turn count and connection view
// across the row (keepsTakeBookkeeping); each other rule it changes is gated on onTakePath, which
// is false for a push row.

// A turn that starts and ends while the claim's session is being compacted ends on the compaction
// in memory alone (turnEnded), and its end reaches the store with the compaction's end
// (compactionOver), as main's does. The claim is restored ready on a plugin that takes tasks,
// holding a push row the first hello leaves unsent, and the compaction is taken over it. The store
// still reads the turn open after its end, and reads it closed once the compaction ends.
//
// The negative control is turnEnded writing that end for every claim the take model keeps
// (endTurnUnderCompaction given keepsTakeBookkeeping, which takeClaim makes true for this push
// row): the store reads the turn closed before the compaction ends.
func TestATurnEndUnderACompactionOverAPushRowOnATakeClaimWaitsForTheCompactionsEnd(t *testing.T) {
	h, finish := compactOverARestoredPushRow(t)
	wantPushRowOnATakeClaim(h)
	h.must(StreamTurnStart{Claim: h.token})
	if _, open := h.store.load(h.token).OpenTurn(); !open {
		t.Fatal("fixture: the store does not read the turn started under the compaction as open")
	}
	h.advance(time.Second)

	h.mustQuiet(StreamTurnEnd{Claim: h.token})

	h.wantState(StateWorking)
	if _, open := h.claim().OpenTurn(); open {
		t.Error("memory reads the turn open after its end")
	}
	if _, open := h.store.load(h.token).OpenTurn(); !open {
		t.Error("the store reads the turn closed before the compaction's end; want its end in memory alone until then")
	}

	finish(nil)

	h.wantState(StateIdle)
	if stored := h.store.load(h.token); stored.State != StateIdle {
		t.Errorf("the stored claim is %s after the compaction's end, want idle", stored.State)
	} else if _, open := stored.OpenTurn(); open {
		t.Error("the store reads the turn open after the compaction's end; want its end written with the give-back")
	}
}

// A death that takes a confirmed task back from a turn writes a record that keeps the told record
// of the earlier launch's end it replaced (EndedWork.Earlier) and names the id its take-back gave
// the task (EndedWork.TookBack), and the let-go of the death's relaunch leaves that id on the
// record, as main's does: main's relaunch record table holds that record for a death in a turn
// (relaunchRecordRow.run). The claim is restored working on a plugin that takes tasks, holding a
// confirmed push row, its record an earlier launch's end that tells; the runtime's verdict that the
// process is gone takes the task back and relaunches the claim.
//
// The negative control is letGo clearing the id for every claim the take model keeps
// (keepsTakeBookkeeping, which takeClaim makes true for this push row): the record names no id.
func TestADeathsTakeBackOfAPushRowOnATakeClaimKeepsItsIDThroughTheRelaunch(t *testing.T) {
	h := newBareTakeHarness(t)
	h.restore(pushRowWorkingOnATakeClaim("an older delivery"))
	wantPushRowOnATakeClaim(h)
	confirmed := h.pending().ID

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	taken := h.pending()
	if taken.ID == confirmed || !taken.Interrupted || !taken.ConfirmedAt.IsZero() {
		t.Fatalf("fixture: the death left %+v pending, want task %q taken back from its turn", taken, confirmed)
	}
	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; !e.Died || e.Earlier == nil || e.TookBack != taken.ID {
			t.Errorf("after the relaunch the record is %+v; want the death's, keeping the earlier end and naming the take-back's id %q",
				e, taken.ID)
		}
	}
}

// A verdict that finds the process running ends a false death whose record replaced the told
// record of an earlier launch's end, and puts that record back as it stood (reportedProcess), the
// id an earlier death's take-back gave a task (EndedWork.TookBack) included, as main's read does.
// The claim is restored working on a plugin that takes tasks, holding a confirmed push row, its
// record such an earlier end. The runtime's verdict that the process is gone takes the task back,
// the store does not answer the relaunch's lifecycle check, so the claim keeps its process, and the
// runtime's next verdict finds that process running.
//
// The negative control is reportedProcess clearing the id for every claim the take model keeps
// (keepsTakeBookkeeping, which takeClaim makes true for this push row): the record put back names
// no id.
func TestARunningVerdictOverAPushRowOnATakeClaimPutsBackTheEarlierRecordWhole(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.Store = &epochStore{memStore: h.store, epoch: 1, unanswered: 1}
	c := pushRowWorkingOnATakeClaim("an older delivery")
	c.TreeEpoch = 1
	earlier := c.EndedWork
	earlier.TookBack = "the id an earlier death's take-back gave its task"
	c.EndedWork = earlier
	h.restore(c)
	wantPushRowOnATakeClaim(h)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); !errors.Is(err, errUnanswered) {
		t.Fatalf("the death answered %v, want the relaunch's unanswered lifecycle check", err)
	}
	if e := h.claim().EndedWork; !e.Died || e.Earlier == nil || e.Earlier.TookBack != earlier.TookBack {
		t.Fatalf("fixture: the death's record is %+v, want one keeping the earlier end", e)
	}

	h.observe(runtime.Alive)

	for _, c := range []Claim{h.claim(), h.store.load(h.token)} {
		if e := c.EndedWork; e.Died || e.Cause != earlier.Cause || e.TookBack != earlier.TookBack {
			t.Errorf("after the running verdict the record is %+v; want the earlier end put back with its id %q",
				e, earlier.TookBack)
		}
	}
}

// pushRowWorkingOnATakeClaim is a claim working on a plugin that takes tasks, holding a confirmed
// push row (Number == 0), its record the told end of the launch before (EndedWork) told by toldBy.
func pushRowWorkingOnATakeClaim(toldBy string) Claim {
	c := fixture(StateWorking)
	c.PluginContract = testTakeContract
	c.EndedWork = EndedWork{At: epoch.Add(-time.Hour), Cause: "an earlier launch ended", Generation: c.Generation - 1,
		Turn: true, TaskTurn: true, Reported: true, Told: true, ToldBy: toldBy}
	return c
}

// wantPushRowOnATakeClaim holds the fixture to a claim whose plugin takes tasks holding a push
// row, the claim each test here is about.
func wantPushRowOnATakeClaim(h *takeHarness) {
	h.t.Helper()
	if c := h.claim(); c.PluginContract < h.deps.TaskTakeContract || h.deps.TaskTakeContract == 0 || c.Pending == nil || c.Pending.Number != 0 {
		h.t.Fatalf("fixture: plugin contract %d at switch %d, pending %+v; want a claim whose plugin takes tasks holding a push row",
			c.PluginContract, h.deps.TaskTakeContract, c.Pending)
	}
}
