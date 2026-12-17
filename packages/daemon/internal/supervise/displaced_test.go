package supervise

// A process the runtime reports ended with a pod the daemon itself replaced while it ran
// (runtime.Observation.Displaced: the Sandbox runtime replacing a role's issue pod to launch
// another role there, LEGION-729) is not a death: these tests pin that the claim is relaunched at
// once on its recorded session, charging neither a launch failure nor a death, however often it
// happens, and that a held suspension ends in a suspension instead.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// observeDisplaced is the runtime's verdict that the claim's process ended with a pod the daemon
// replaced: the field, beside the kind the runtime read the pod as.
func (h *harness) observeDisplaced(kind runtime.ObservationKind) {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: kind, At: h.clock.Now(), Displaced: true}})
}

// A claim in any live state whose pod the daemon replaced, whether the runtime reads the pod gone
// or another pod in its place, is relaunched at once and charged nothing, where a death charges a
// launch failure (TestAProcessFoundGoneIsRelaunchedAsTheSameSession). A registered claim resumes
// its recorded session after the ended incarnation; one that never registered spawns again.
func TestAProcessEndedWithAPodTheDaemonReplacedIsRelaunchedChargingNothing(t *testing.T) {
	t.Parallel()
	for _, kind := range []runtime.ObservationKind{runtime.Gone, runtime.NotRecordedProcess} {
		for _, state := range liveStates {
			t.Run(string(kind)+"/"+string(state), func(t *testing.T) {
				h := newHarness(t)
				h.reach(state)
				ended := h.locator()

				h.observeDisplaced(kind)

				h.wantState(StateLaunching)
				h.wantBudgets(Budgets{})
				if registered := state != StateLaunching && state != StateShimConnected; registered {
					resume := h.wantCalls("Resume", 1)[0]
					if resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
						t.Fatalf("resumed %+v from %+v, want the recorded session after the ended incarnation, at generation 2", resume.Spec, resume.Previous)
					}
				} else {
					spawned := h.wantCalls("Spawn", 2)[1]
					if spawned.Spec.ResumeSessionFile != "" || spawned.Spec.Generation != 2 {
						t.Fatalf("relaunched with %+v, want a fresh spawn at generation 2: the claim recorded no session", spawned.Spec)
					}
				}
				h.relaunched()
				h.wantState(StateReady)
			})
		}
	}
}

// A process the daemon's replacement ends mid-turn gives its task back (interrupted), as a death in
// a turn does, but counts no death with work outstanding: more replacements in a row than the launch
// failure limit leave the claim relaunched each time, its task re-sent, never failed.
func TestReplacementsMidTurnInterruptTheTaskWithoutEverFailingTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	sent := h.wantPrompts(1)[0].DeliveryID

	for replaced := 1; replaced <= testLimits().LaunchFailures+1; replaced++ {
		h.observeDisplaced(runtime.NotRecordedProcess)

		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		if p := h.pending(); !p.Interrupted || p.ID == sent || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending after replacement %d = %+v, want the task taken back, unconfirmed and interrupted", replaced, p)
		}
		h.relaunched()
		resent := h.wantPrompts(1 + replaced)[replaced]
		if !strings.HasSuffix(resent.Message, "implement the plan") {
			t.Fatalf("re-sent %+v after replacement %d, want the task", resent, replaced)
		}
		sent = resent.DeliveryID
		h.must(StreamTurnStart{Claim: testToken})
	}
}

// A held suspension is not waited out for a process that ended with its pod: there is no turn left
// to end. The replacement ends the hold as a death does (endHeld): the claim is suspended at once,
// charged nothing, and nothing is launched only to be suspended again.
func TestAReplacementWithAHeldSuspensionSuspendsTheClaimChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: testToken})
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}

	h.observeDisplaced(runtime.Gone)

	h.wantState(StateSuspended)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", 1)
	h.wantCalls("Resume", 0)
	if claim := h.claim(); claim.SuspensionHeld {
		t.Fatalf("claim %+v after the replacement, want the held suspension ended", claim)
	}
}

// An update round's replacement ends its pod's processes with a signal, and the dying agent
// reports the end of the turn it was in, and the result of that turn's prompt, before the runtime
// reports its process gone. The hold the replacement's last word put on the process
// (HoldForPodReplacement) keeps the task of that turn through both, and through the round's end:
// nothing is retired and nothing is sent to the dying process. The displacement then takes the
// task back, and the relaunch resumes the claim's own session and is sent the task behind the
// sentence of its turn cut off. Without the hold, the turn's end retires the task, and the
// relaunched process is sent nothing.
func TestAReplacementsHoldKeepsTheCutOffTurnsTaskForTheRelaunch(t *testing.T) {
	t.Parallel()
	const task = "push work 2 and verify"
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: task})
	h.must(StreamTurnStart{Claim: h.token})
	cut := h.wantPrompts(1)[0].DeliveryID
	ended := h.locator()

	if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
		t.Fatalf("the hold of the claim's process = %v, want it held", err)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: cut, AgentInvoked: true, Status: "aborted"})
	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})

	if p := h.claim().Pending; p == nil || p.ID != cut || p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the dying process's turn ended, want %s still held confirmed", p, cut)
	}
	h.wantPrompts(1)

	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
	h.observeDisplaced(runtime.Gone)
	h.relaunched()

	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != ended || resume.Spec.ResumeSessionFile != sessionFile {
		t.Fatalf("resumed %+v from %+v, want the claim's own session after the replaced incarnation", resume.Spec, resume.Previous)
	}
	resent, p := h.wantPrompts(2)[1], h.pending()
	if resent.DeliveryID != p.ID || p.ID == cut || !p.Interrupted || !strings.HasSuffix(resent.Message, "\n\n"+task) {
		t.Fatalf("the relaunch was sent %+v for %+v, want the interrupted task under a fresh id", resent, p)
	}
}

// A hold whose replacement took nothing is released, and what it kept is decided as the turn's
// end would have decided it: the turn that ended under the hold, with its prompt's result, retires
// its task, and nothing is sent again. A release that names another replacement releases nothing,
// and a hold is put only on the process, the pod and the round's opening the last word read.
func TestAReleasedHoldSettlesTheTurnThatEndedUnderIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: "push work 2"})
	h.must(StreamTurnStart{Claim: h.token})
	done := h.wantPrompts(1)[0].DeliveryID
	opened, incarnation := *h.claim().UpdateOpenedAt, h.locator().Incarnation

	for _, stale := range []struct {
		name        string
		round       string
		opened      time.Time
		incarnation string
	}{
		{"another pod's round", PodRound(testOtherPod), opened, incarnation},
		{"another process", testRound, opened, "another-incarnation"},
		{"another opening of the round", testRound, opened.Add(time.Second), incarnation},
	} {
		if err := h.m.HoldForPodReplacement(h.ctx, stale.round, stale.opened, stale.incarnation, "replacement-0"); !errors.Is(err, ErrPodReplacementStale) {
			t.Fatalf("a hold over %s = %v, want ErrPodReplacementStale", stale.name, err)
		}
	}
	h.m.mu.Lock()
	busy := h.m.HoldForPodReplacement(h.ctx, testRound, opened, incarnation, "replacement-0")
	h.m.mu.Unlock()
	if !errors.Is(busy, ErrMachineBusy) {
		t.Fatalf("a hold while the machine decides = %v, want ErrMachineBusy", busy)
	}

	if err := h.m.HoldForPodReplacement(h.ctx, testRound, opened, incarnation, "replacement-1"); err != nil {
		t.Fatalf("the hold of the claim's process = %v, want it held", err)
	}
	if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	h.must(StreamPromptResult{Claim: h.token, DeliveryID: done, AgentInvoked: true, Status: "completed"})
	h.must(RoundHoldReleased{Claim: h.token, Hold: PodReplacementHold{Incarnation: incarnation, Operation: "replacement-0", PodUID: testRoundPod}})
	if p := h.claim().Pending; p == nil || p.ID != done || p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after a release of another replacement, want %s still held confirmed", p, done)
	}

	hold := h.claim().PodReplacement
	if err := h.store.ReleasePodReplacement(h.ctx, h.token, hold); err != nil {
		t.Fatal(err)
	}
	h.must(RoundHoldReleased{Claim: h.token, Hold: hold})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v after its hold was released, want the task its finished turn ran retired", p)
	}
	h.wantPrompts(1)
}

func TestAReplacementsHoldSurvivesAFailedTakeBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"owed write", errBoom},
		{"refused write and rebuild", checkRefusal()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.must(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: "push work 2"})
			h.must(StreamTurnStart{Claim: h.token})
			ended := h.locator()
			if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
				t.Fatal(err)
			}
			if err := h.handleQuiet(StreamTurnEnd{Claim: h.token}); err != nil {
				t.Fatal(err)
			}
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: "outbox:42", AgentInvoked: true, Status: "aborted"})

			h.store.fail("PutDelivery", tc.err)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}
			if err := h.handle(gone); !errors.Is(err, tc.err) {
				t.Fatalf("the failed take-back returned %v, want %v", err, tc.err)
			}
			h.store.fail("PutDelivery", nil)
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: "outbox:42", AgentInvoked: true, Status: "aborted"})
			for where, c := range map[string]Claim{"memory": h.claim(), "store": h.store.load(h.token)} {
				if p := c.Pending; p == nil || p.ID != "outbox:42" || p.ConfirmedAt.IsZero() || p.Interrupted {
					t.Fatalf("%s holds %+v after the failed take-back and late result, want outbox:42 still confirmed", where, p)
				}
			}
			h.wantCalls("Resume", 0)
			h.wantPrompts(1)

			h.clock.setNow(h.clock.Now().Add(testProbe))
			h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
			h.must(gone)
			h.relaunched()
			resent := h.wantPrompts(2)[1]
			if resent.DeliveryID == "outbox:42" || !strings.HasSuffix(resent.Message, "\n\npush work 2") {
				t.Fatalf("the retry sent %+v, want the task taken back under a fresh id", resent)
			}
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: "outbox:42", AgentInvoked: true, Status: "completed"})
			if p := h.claim().Pending; p == nil || p.ID != resent.DeliveryID || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the old result changed the retry's pending task: %+v", p)
			}
		})
	}
}
