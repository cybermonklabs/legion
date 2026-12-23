package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A machine whose claim is over leaves the supervisor (Evict) only once no decision is in flight:
// an eviction asked while one is deciding answers false at once, without waiting for the lock,
// and is tried again when that decision ends. An evicted machine decides nothing more: every event
// and every locked call answers ErrEvicted, a process read gives no answer, and nothing is written.
// A machine of a claim that is not over is never evicted.
//
// The claim is queued and its issue has left the workflow for good (overHarness), and the stop
// writes it queued again, which the store answers is over (Store.PutClaim). Without the port no
// claim is over, so the idle machine is never evicted and the test fails there.
func TestAnEvictedMachineDecidesNothing(t *testing.T) {
	t.Run("a decision in flight keeps its machine", func(t *testing.T) {
		h := overHarness(t)
		h.must(RequestStop{Claim: testToken, By: AskedByOperator})
		h.wantState(StateQueued)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		quiescent := make(chan struct{}, 2)
		h.m.OnQuiescent(func(*Machine) { quiescent <- struct{}{} })
		entered, release := make(chan struct{}), make(chan struct{})
		ctx := Standing(h.ctx, func(context.Context) (bool, error) {
			close(entered)
			<-release
			return true, nil
		})
		done := make(chan error, 1)
		go func() { done <- h.m.Handle(ctx, RequestStop{Claim: testToken, By: AskedByOperator}) }()
		testwait.Receive(t, "the decision's standing check", entered)
		evicted := make(chan bool, 1)
		go func() { evicted <- h.m.Evict() }()
		if testwait.ReceiveWithin(t, 5*time.Second, "the eviction's answer", "eviction waited for the in-flight decision", evicted) {
			t.Error("evicted a machine with a decision in flight")
		}
		close(release)
		if err := testwait.Receive(t, "the decision's end", done); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			testwait.Receive(t, "the decision and the eviction's retry both becoming quiescent", quiescent)
		}
		if !h.m.Evict() {
			t.Fatal("the idle machine of a claim that is over was not evicted")
		}
		before := len(h.store.history())
		if err := h.m.Handle(h.ctx, RequestStop{Claim: testToken, By: AskedByOperator}); !errors.Is(err, ErrEvicted) {
			t.Fatalf("an event on the evicted pointer returned %v, want ErrEvicted", err)
		}
		if err := h.m.EntryGiven(h.ctx, "", 1); !errors.Is(err, ErrEvicted) {
			t.Errorf("EntryGiven returned %v, want ErrEvicted", err)
		}
		if _, err := h.m.RetireLookTask(h.ctx, CheckLook{}, true); !errors.Is(err, ErrEvicted) {
			t.Errorf("RetireLookTask returned %v, want ErrEvicted", err)
		}
		published := false
		if _, err := h.m.PublishUpdateAsk(h.ctx, "round", func(context.Context) (bool, error) {
			published = true
			return true, nil
		}); !errors.Is(err, ErrEvicted) || published {
			t.Errorf("PublishUpdateAsk returned %v and published=%t, want ErrEvicted and no publish", err, published)
		}
		if _, err := h.m.ReviewHeadHolds(h.ctx); !errors.Is(err, ErrEvicted) {
			t.Errorf("ReviewHeadHolds returned %v, want ErrEvicted", err)
		}
		if got := h.m.ReadProcess(h.ctx); got != ProcessUnanswered {
			t.Errorf("ReadProcess returned %v, want no answer", got)
		}
		if got := len(h.store.history()); got != before {
			t.Errorf("the evicted pointer wrote %d claims, want none", got-before)
		}
	})
	t.Run("a live machine is not evicted", func(t *testing.T) {
		h := newHarness(t)
		if h.m.Evict() {
			t.Fatal("evicted a live machine")
		}
	})
}

// An eviction asked while a read holds the machine's lock, which ends without unlock, answers false
// and is tried again once that read lets the lock go, where the machine of a claim that is over
// leaves. Without the port no claim is over, so the retry never evicts and the test fails there.
func TestOverEvictionRetriesAfterAReadReleasesTheLock(t *testing.T) {
	h := overHarness(t)
	h.must(RequestStop{Claim: testToken, By: AskedByOperator})
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	retry := make(chan struct{}, 1)
	h.m.OnQuiescent(func(m *Machine) {
		if m.Evict() {
			retry <- struct{}{}
		}
	})
	// Claim and other read-only operations hold this lock without calling unlock.
	h.m.mu.Lock()
	evicted := h.m.Evict()
	h.m.mu.Unlock()
	if evicted {
		t.Fatal("eviction succeeded while a reader held the lock")
	}
	testwait.Receive(t, "the eviction retried after the reader released the lock", retry)
}

// A late registration of a claim that is over is refused as its machine would refuse it
// (RetiredRegistrationRefusal), through the request's own fence first: a stale generation and
// another session are the fence's refusals, and the claim's own session meets the table's refusal
// of a registration in its state. A claim that is not over is refused nothing here: a queued claim
// whose row is not marked over, and a claim in another state whose memory still holds a mark from
// before its launch. Without the port no claim is over, so the refusals never come.
func TestOverRegistrationRefusalUsesTheRequestFence(t *testing.T) {
	t.Parallel()
	c := Claim{Token: testToken, State: StateQueued, Over: true, Generation: 2, Session: "ses-fixed"}
	for _, tc := range []struct {
		name       string
		generation uint64
		session    string
		want       error
		text       string
	}{
		{"stale generation", 1, "ses-fixed", claim.StaleGeneration, ""},
		{"different session", 2, "ses-other", claim.SameAgentRefusal, ""},
		{"same session", 2, "ses-fixed", nil, "register refused: the claim is queued (no launch has minted a boot token)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err, over := RetiredRegistrationRefusal(&c, tc.generation, tc.session)
			if !over || err == nil {
				t.Fatalf("over=%t err=%v, want a refusal", over, err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("refusal = %v, want %v", err, tc.want)
			}
			if tc.text != "" && err.Error() != tc.text {
				t.Errorf("refusal = %q, want %q", err, tc.text)
			}
		})
	}
	for name, live := range map[string]Claim{
		"a queued claim not marked over":           {Token: testToken, State: StateQueued, Generation: 2, Session: "ses-fixed"},
		"a ready claim holding a mark from before": {Token: testToken, State: StateReady, Over: true, Generation: 2, Session: "ses-fixed"},
	} {
		if err, over := RetiredRegistrationRefusal(&live, 2, "ses-fixed"); over || err != nil {
			t.Errorf("%s returned over=%t err=%v, want no refusal", name, over, err)
		}
	}
}
