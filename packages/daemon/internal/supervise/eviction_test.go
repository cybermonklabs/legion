package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
		published := false
		if _, err := h.m.PublishUpdateAsk(h.ctx, "round", func(context.Context) (bool, error) {
			published = true
			return true, nil
		}); !errors.Is(err, ErrEvicted) || published {
			t.Errorf("PublishUpdateAsk returned %v and published=%t, want ErrEvicted and no publish", err, published)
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
	h.m.mu.Lock()
	evicted := h.m.Evict()
	h.m.mu.Unlock()
	if evicted {
		t.Fatal("eviction succeeded while a reader held the lock")
	}
	testwait.Receive(t, "the eviction retried after the reader released the lock", retry)
}
