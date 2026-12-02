package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// unsentAsk is the claim as this daemon restores it from an older daemon's record when that
// daemon asked round with a task that no take holds: a delivery under an id of the round's own
// (updateTaskID), queued under the claim's next number as that daemon's record numbers it
// (Claim.TaskWritten), UpdateTaskedAt stamped as that daemon stamped it when it queued the task
// (markAsked), and the task's value in the bucket, as the first boot writes every owed value
// (seedValue). This daemon queues no such task and accepts no take of it (takeable drops it). The
// deploy then replaces the daemon (restart), so the claim comes back holding the ask pending, and
// the worker sees its value and takes it at the first event that finds its host idle. The claim
// is in round already, in the state the caller left it in.
func (h *takeHarness) unsentAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round)
}

// leftAsk is unsentAsk for an ask whose take the older daemon accepted before the deploy, its
// turn still to come (tookAsk): the worker holds the ask's words, and the next turn that starts
// is that take's turn (Delivery.awaitsStart). It is the take's form of a sent task.
func (h *takeHarness) leftAsk(round string) Delivery {
	h.t.Helper()
	return h.olderDaemonsAsk(round, func(d *Delivery) { d.ConfirmedAt, d.TakenText = epoch, d.Task })
}

// olderDaemonsAsk is unsentAsk and leftAsk. set, when it is given, changes the ask as the older
// daemon stored it, for a case whose ask that daemon had moved on from its queue: a take it
// accepted (tookAsk), a ladder step it took after a provider error. A take the older daemon
// accepted is recorded as its record recorded it (Claim.TaskTaken and the take at the value's
// revision), and the harness's worker remembers having taken that value, as the worker that took
// it does, so it does not take it a second time.
//
// The daemon the restart builds is the daemon the test set up: a test that writes h.m.deps
// before this call (a PluginContract this daemon speaks, apart from the claim's own) gets that
// daemon back. restart builds the new machine from h.deps, so h.m.deps is copied to h.deps
// first.
func (h *takeHarness) olderDaemonsAsk(round string, set ...func(*Delivery)) Delivery {
	h.t.Helper()
	h.markAsked(round)
	c := h.claim()
	if c.Pending != nil {
		h.t.Fatalf("the claim already holds %+v; the older daemon queued its ask into a free slot", *c.Pending)
	}
	ask := Delivery{ID: updateTaskID(round), Task: UpdateTask(claim.RoleImplementer, round, testReasons, epoch.Add(time.Hour)),
		QueuedAt: h.clock.Now(), Number: c.TaskWritten + 1}
	for _, change := range set {
		change(&ask)
	}
	c.TaskWritten, c.Pending = ask.Number, &ask
	h.seedValue(&c)
	if ask.taken() {
		c.TaskTaken = ask.Number
		c.TaskSeenRevision, c.TaskTakeState = c.TaskWrittenRevision, TakeAccepted
		value := TaskValue{Number: ask.Number, Epoch: c.TaskWrittenRevision.Epoch, Revision: c.TaskWrittenRevision.Revision}
		w := &h.worker
		w.at(c.Generation)
		w.seen[value], w.asked[value] = true, true
	}
	if err := h.store.PutClaimAndDelivery(h.ctx, c, ask); err != nil {
		h.t.Fatalf("store the older daemon's ask of %s: %v", round, err)
	}
	h.deps = h.m.deps
	h.restart()
	if p := h.claim().Pending; p == nil || p.ID != ask.ID {
		h.t.Fatalf("the restored claim holds %+v, want the older daemon's ask %s", p, ask.ID)
	}
	return ask
}

// wantDropped fails the test unless the worker's last take was answered dropped: the record no
// longer owes the task the value named, and the value is gone.
func (h *takeHarness) wantDropped() {
	h.t.Helper()
	if answers := h.worker.answers; len(answers) == 0 || answers[len(answers)-1].Outcome != TakeOutcomeDropped {
		h.t.Fatalf("the worker's takes were answered %+v, want the last one dropped", answers)
	}
}

// inPod brings the harness's claim up to ready in the pod with this uid, so the round the test
// opens over it is its own pod's.
func (h *takeHarness) inPod(pod string) {
	h.t.Helper()
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.reach(StateReady)
}

// An ask's delivery id is the one record of which round it is of, and a take-back keeps it: a
// death in the turn of the ask's take takes the ask back under the id and the number it had
// (interrupted), so it is still an ask of its round. An ask that lost its round would read as a
// phase task, and the relaunch's take would hand the older daemon's words to the worker again.
// The death is the path a restored claim meets: the turn of the take the older daemon accepted
// starts, and the claim's process dies in it. The relaunch comes up in the round's own pod, so
// the claim is still in the round, and the take its worker makes at the ready is dropped rather
// than accepted. The drop leaves the claim holding nothing while the record of what the death
// ended tells of the turn it cut off, so the claim is given the daemon's own delivery of that
// record in its place (takeable, queueRelaunch, dispatch://INFRA-3276 R3), which the worker
// takes next.
func TestTakeBackOfAnAskKeepsItsRound(t *testing.T) {
	h := updateTakeHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	ask := h.leftAsk(testRound)
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); p.ID != ask.ID || !p.startRecorded() {
		t.Fatalf("pending = %+v, want the older daemon's ask in the turn of the take it accepted", p)
	}
	sent := len(h.prompts())

	// The process dies in that turn: the ask goes back to waiting under its id and its number.
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testRoundPod, 1)})
	h.observe(runtime.Gone)

	back := h.pending()
	if back.ID != ask.ID || back.Number != ask.Number || back.taken() {
		t.Fatalf("pending = %+v, want the ask %s taken back under its id and number %d", back, ask.ID, ask.Number)
	}
	if !asksRound(back.ID, testRound) {
		t.Fatalf("the ask taken back = %q, want it still an ask of the round %q", back.ID, testRound)
	}

	h.relaunched()

	h.wantRound(testRound)
	if c := h.claim(); c.UpdateLeftRound != "" {
		t.Fatalf("the claim left %q, want it still in the round: its process came up in the round's own pod", c.UpdateLeftRound)
	}
	for _, p := range h.wantPrompts(sent) {
		if p.DeliveryID == ask.ID {
			t.Fatalf("take %+v carries the older daemon's ask, want it dropped and never taken", p)
		}
	}
	h.wantDropped()
	p := h.claim().Pending
	if p == nil || !p.Relaunch() || HoldsTask(p) {
		t.Fatalf("pending after the relaunch's ready = %+v, want the older daemon's ask dropped and the daemon's own delivery of what the death ended in its place", p)
	}
	if d, held := h.store.delivery(h.token); held && HoldsTask(&d) {
		t.Errorf("the store still holds %+v, want the older daemon's ask deleted", d)
	}
	if value, held := h.taskValues().value(h.token); !held || value.Number != p.Number {
		t.Errorf("the bucket holds %+v (%v), want the value of the daemon's own delivery, task %d, in place of the dropped ask's", value, held, p.Number)
	}
	if told := h.mustTake(); told != RelaunchSentence(h.claim().EndedWork) {
		t.Errorf("the take after the drop was answered %q, want the sentence of what the death ended", told)
	}
}

// The older daemon's ask of a round the claim has left is dropped at the worker's take, and its
// value deleted, because takeable drops every `update:` task: the words name a round whose pod is
// gone, and no session of this claim will ever answer it. A drop whose write failed — which
// leaves the store holding the dead pod's ask, exactly as a daemon that died between the two
// writes does — fails the take it was made in, which its worker never sends again, so the take is
// recorded refused at its revision (undecided) and the sweep's observation makes the drop again
// where it asks takeable as the take did (offerPending), after a restart too. The claim's next
// task is taken behind it.
func TestTakeOfAnAskOfARoundTheClaimLeftIsDroppedAndItsValueDeleted(t *testing.T) {
	const task = "review the pull request"
	h := updateTakeHarness(t, PodUpdateContract)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	ask := h.unsentAsk(testRound)

	// The pod dies and the claim comes up in another one; the worker's take at the ready meets
	// the drop, and the drop's write fails.
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 1)})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	h.store.fail("RetireDelivery", errBoom)
	h.ready()
	h.store.fail("RetireDelivery", nil)
	if d, held := h.store.delivery(h.token); !held || d.ID != ask.ID {
		t.Fatalf("the store holds %+v (held %v), want the dead pod's ask the failed drop left", d, held)
	}

	h.restart()
	h.observe(runtime.Alive)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v, want the dead pod's ask dropped in the new pod", p)
	}
	if d, held := h.store.delivery(h.token); held {
		t.Fatalf("the store holds %+v, want the dead pod's ask dropped by the sweep", d)
	}
	if _, held := h.taskValues().value(h.token); held {
		t.Error("the bucket still holds the dropped ask's value")
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})

	if sent := h.wantPrompts(1)[0]; sent.Message != task {
		t.Errorf("the take after the drop carried %q, want the next task %q", sent.Message, task)
	}
}

// An open round refuses the take of a task only once its worker has answered it (claimHold's
// answeredOpenRound), so only then is a task held back from the claim. A claim that has not
// answered — here one whose turn of an older daemon's ask ended with no call, which is no answer
// (dispatch://INFRA-2981 R9) — is a claim whose worker takes its task, and INFRA-264 is what
// refusing its completion looks like — a tester whose first turn an Envoy message started ran its
// whole phase and was answered that it belonged to no run.
//
// The third shape, an open round nobody has answered with a phase task pending, holds nothing
// back either: the hold reads the worker's answer alone, and the round's ask is a message on the
// role's topic rather than a task the claim holds (TestPodUpdateLeavesTheTaskAWorkingClaimHolds).
func TestTakeIsRefusedByAnUpdateRoundOnlyOnceTheWorkerAnsweredIt(t *testing.T) {
	const task = "review the pull request"
	for _, tc := range []struct {
		name string
		// answers is whether the worker calls ready_for_update in the turn of the round's ask,
		// before the task is delivered. A turn that ends with no call answers nothing.
		answers bool
		wantRun uint64
	}{
		{name: "a round whose ask's turn ended with no call", wantRun: 7},
		{name: "a round the worker answered", answers: true, wantRun: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := updateTakeHarness(t, PodUpdateContract)
			h.reach(StateReady)
			h.openUpdate(testRound, testReasons)
			h.leftAsk(testRound)
			// The worker runs the turn of the take the older daemon accepted of its ask, and
			// answers in it or not; the finish of that turn retires the ask, so the phase's task
			// is queued behind it.
			h.must(StreamTurnStart{Claim: h.token})
			if tc.answers {
				h.signalUpdate("c0ffee")
			}
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: task, Generation: 7})

			claim := h.claim()
			if claim.answeredOpenRound() != tc.answers {
				t.Fatalf("answeredOpenRound = %v, want %v: the hold is the worker's answer, not the round's being open",
					claim.answeredOpenRound(), tc.answers)
			}
			if tc.answers {
				answers := h.worker.answers
				if len(answers) == 0 {
					t.Fatal("the worker asked to take nothing after the answer, want its take refused")
				}
				if last := answers[len(answers)-1]; last.Outcome != TakeOutcomeRefused || last.Hold != HoldUpdateRound {
					t.Fatalf("the take of the task after the answer = %+v, want it refused by %q", last, HoldUpdateRound)
				}
				h.wantPrompts(0)
			} else if sent := h.wantPrompts(1)[0]; sent.Message != task {
				t.Fatalf("the take of the task = %+v, want the task %q accepted", sent, task)
			}
			if run := claim.ServingRun(); run != tc.wantRun {
				t.Fatalf("the claim serves run %d, want %d: a completion of this turn is judged by it", run, tc.wantRun)
			}
			if p := claim.Pending; p == nil || p.Task != task {
				t.Fatalf("pending = %+v, want the task %q, which no case here finishes", p, task)
			}
		})
	}
}

func updateTakeHarness(t *testing.T, contract int) *takeHarness {
	t.Helper()
	return newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.PluginContract = max(contract, d.TaskTakeContract) })
}
