package supervise

import "testing"

func TestAStaleClaimHoldsItsTaskUntilItsReplacementRegistersOnThisDaemonsContract(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.deps.PluginContract, h.m.deps.PluginContract = refreshContract, refreshContract
	h.m.deps.PluginRelaunchable = true

	h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

	h.wantPrompts(sent)
	if h.m.View().WakeWaiting != nil {
		t.Fatalf("the claim holds the wake %+v, want none: this task is held by the contract, not by a launch",
			h.m.View().WakeWaiting)
	}
	if p := h.pending(); p.Task != next || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task delivered to the stale claim is %+v, want %q queued unread: every `legion` call of the process it would reach is refused",
			p, next)
	}

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep", Credit: h.m.deps.RefreshGate.Admit()})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantPrompts(sent)
	if p := h.pending(); p.Task != next || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task after the relaunch's turn is %+v, want %q still waiting: no turn of it ever ran", p, next)
	}

	h.relaunched()

	if got := h.claim(); got.PluginContract != refreshContract {
		t.Fatalf("the relaunched claim records contract %d, want this daemon's %d", got.PluginContract, refreshContract)
	}
	ended := h.claim().EndedWork
	if ended.Cause != endStalePlugin || ended.Reported || !ended.Tells() {
		t.Fatalf("the relaunch recorded %+v, want an untold, unreported end of the stale plugin's process", ended)
	}
	if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
		t.Fatalf("the prompt after the relaunch is %+v, want the task %q behind the relaunch's sentence, to the process this daemon serves", got, want)
	}
}

func TestAClaudeCodeRolesClaimInAPodIsSentItsTaskOnAnEarlierContract(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	h := newHarness(t)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	h.m.deps.NoPluginInstall = func(Claim) bool { return true }

	h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

	if got := h.wantPrompts(sent + 1)[sent]; got.Message != next {
		t.Fatalf("the prompt to the claim no install reaches is %+v, want the task %q at once: nothing will ever relaunch it",
			got, next)
	}
	if got := h.claim(); got.PluginContract == refreshContract {
		t.Fatalf("the claim records contract %d, want the earlier one it registered on: this test is of a stale claim",
			got.PluginContract)
	}
}

func TestAStaleClaimOnADaemonThatCanRelaunchOntoNoPluginIsSentItsTask(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	h := newHarness(t)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.m.deps.PluginContract = refreshContract

	h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

	if got := h.wantPrompts(sent + 1)[sent]; got.Message != next {
		t.Fatalf("the prompt to the stale claim of a degraded daemon is %+v, want the task %q at once: no relaunch is coming for it",
			got, next)
	}
}
