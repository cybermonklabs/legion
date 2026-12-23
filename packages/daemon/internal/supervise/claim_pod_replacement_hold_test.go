package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A replacement's hold is read back from the store by a restarted daemon before any turn's end can
// retire the task it keeps: whether the restart comes with the hold put and the turn still running,
// or after the dying process's turn ended under the hold, the end the new daemon reads leaves the
// task confirmed for the displacement, which takes it back for the relaunch.
func TestAReplacementHoldRestoresBeforeATurnsEndCanRetireItsTask(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"prepared", "turn end persisted"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.must(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: "push work 2"})
			h.must(StreamTurnStart{Claim: h.token})
			h.take()
			ended := h.locator()
			if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
				t.Fatal(err)
			}
			if stage == "turn end persisted" {
				if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
					t.Fatal(err)
				}
			}
			h.restart()
			if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
				t.Fatal(err)
			}
			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
			if p := h.claim().Pending; p == nil || p.ID != "outbox:42" || p.ConfirmedAt.IsZero() {
				t.Fatalf("after restart at %s the task is %+v, want outbox:42 still confirmed for the displacement", stage, p)
			}
			h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
			h.observeDisplaced(runtime.Gone)
			h.relaunched()
			if p := h.claim().Pending; p == nil || p.ID != "outbox:42" || !p.Interrupted || !p.ConfirmedAt.IsZero() {
				t.Fatalf("after the displacement the task is %+v, want outbox:42 interrupted and unconfirmed", p)
			}
		})
	}
}

func TestAReplacementHoldSurvivesARefusedDepartureAfterItsTaskWasTakenBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(RequestDeliver{Claim: h.token, ID: "outbox:42", Task: "push work 2"})
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	ended := h.locator()
	if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
		t.Fatal(err)
	}
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	refusal := checkRefusal()
	h.store.fail("PutClaim", refusal)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}
	if err := h.handle(gone); !errors.Is(err, refusal) {
		t.Fatalf("departure returned %v, want the refused claim write", err)
	}
	h.store.fail("PutClaim", nil)
	h.restart()
	c := h.claim()
	if !c.PodReplacement.Matches(c.Locator) || c.Locator.Incarnation != ended.Incarnation ||
		c.Pending == nil || c.Pending.ID != "outbox:42" || !c.Pending.Interrupted {
		t.Fatalf("refused departure/restart lost the process-bound preparation or interrupted task: %+v", c)
	}
	h.wantPrompts(1)
	h.clock.setNow(h.clock.Now().Add(testProbe))
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
	h.must(gone)
	h.relaunched()
	if got := h.wantPrompts(2)[1].DeliveryID; got != c.Pending.ID {
		t.Fatalf("the new process received %s, want the already-taken-back task %s", got, c.Pending.ID)
	}
	if hold := h.store.load(h.token).PodReplacement; hold != (PodReplacementHold{}) {
		t.Fatalf("committed departure kept the old preparation: %+v", hold)
	}
}
