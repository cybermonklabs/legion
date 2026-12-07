package supervise

import "testing"

// A push row (Number == 0) stays on the push path for its whole life, on a claim whose plugin
// takes tasks too, and the push path keeps main's rule for a confirmation with no result
// recorded (Machine.restoredDoubt): the task waits for its own result and goes out again when
// none comes within the bound. The daemon restart that turns the switch on (TaskTakeContract set
// at boot) builds every claim again from the store, so a push task confirmed before that restart
// is the case this rule exists for: a claim whose plugin already takes tasks then holds a push row
// in doubt. Each row is main's row of TestARestoredDoubtGoesOutAgainWhenNoResultComes, on a claim
// that registered with a plugin that takes tasks, with the switch at zero until the restart and on
// after it.
//
// The negative control is each row with build's doubt skipped for every claim the take model keeps
// (keepsTakeBookkeeping, which takeClaim makes true for this push row): the turn's end retires the
// task as served, though its prompt never answered, and nothing goes out again.
func TestARestoredDoubtOfAPushRowOnATakeClaimGoesOutAgainWhenNoResultComes(t *testing.T) {
	deliver := RequestDeliver{Claim: testToken, Task: "implement the plan"}
	takePlugin := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t)
		h.deps.PluginContract, h.m.deps.PluginContract = testTakeContract, testTakeContract
		h.reach(StateReady)
		if c := h.claim(); c.PluginContract < testTakeContract {
			t.Fatalf("fixture: the claim registered with plugin contract %d, want one that takes tasks (%d)", c.PluginContract, testTakeContract)
		}
		return h
	}
	switchOnAtRestart := func(h *harness, doubt string) {
		h.t.Helper()
		if p := h.store.load(h.token).Pending; p == nil || p.ID != doubt || p.Number != 0 {
			h.t.Fatalf("fixture: the stored row holds %+v before the restart, want the push row %s (Number 0)", p, doubt)
		}
		h.deps.TaskTakeContract = testTakeContract
	}

	t.Run("restart in the turn", func(t *testing.T) {
		h := takePlugin(t)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		gated.release <- struct{}{} // the send's acknowledgement lands: the prompt waits on its result
		h.m.Wait()
		switchOnAtRestart(h, doubt)
		restartInTheTurn(h)
		if !h.m.takeClaim() {
			t.Fatal("fixture: the rebuilt claim is no take claim, so this row proves nothing of one")
		}
		before := len(h.prompts())

		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		wantStillInDoubt(h, doubt, "the turn's end")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})

	t.Run("restart after the turn", func(t *testing.T) {
		h := takePlugin(t)
		gated := gateConn(h)
		doubt := confirmWhileTheSendWaits(h, gated, deliver)
		gated.release <- struct{}{}
		h.m.Wait()
		// The turn ends before its prompt's result, so nothing retires it (resultPending).
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
		if stored := h.store.load(h.token); stored.State != StateIdle {
			t.Fatalf("fixture: the stored claim is %s after the turn's end, want idle", stored.State)
		}
		wantStoredConfirmed(h, doubt)
		switchOnAtRestart(h, doubt)
		restartWithNoShim(h)
		if !h.m.takeClaim() {
			t.Fatal("fixture: the rebuilt claim is no take claim, so this row proves nothing of one")
		}
		before := len(h.prompts())

		h.advance(pastTheWindowsBound)
		h.wantPrompts(before)
		wantStillInDoubt(h, doubt, "the bound's length with no shim")
		h.connect()
		wantStillInDoubt(h, doubt, "the hello")
		h.advance(pastARestartsBound)

		wantResentInDoubt(h, doubt, before, doubtByRestart)
	})
}
