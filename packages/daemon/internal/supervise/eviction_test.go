package supervise

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAnEvictedMachineDecidesNothing(t *testing.T) {
	t.Run("a decision in flight keeps its machine", func(t *testing.T) {
		h := newHarness(t)
		h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateRetired)
		entered, release := make(chan struct{}), make(chan struct{})
		ctx := Standing(h.ctx, func(context.Context) (bool, error) {
			close(entered)
			<-release
			return true, nil
		})
		done := make(chan error, 1)
		go func() { done <- h.m.Handle(ctx, RequestStop{Claim: testToken, By: SuspendedByOperator}) }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the decision did not enter its standing check")
		}
		evicted := make(chan bool, 1)
		go func() { evicted <- h.m.Evict() }()
		select {
		case got := <-evicted:
			if got {
				t.Error("evicted a machine with a decision in flight")
			}
		case <-time.After(5 * time.Second):
			t.Error("eviction waited for the in-flight decision")
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !h.m.Evict() {
			t.Fatal("the idle retired machine was not evicted")
		}
		before := len(h.store.history())
		if err := h.m.Handle(h.ctx, RequestStop{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrEvicted) {
			t.Fatalf("an event on the evicted pointer returned %v, want ErrEvicted", err)
		}
		if err := h.m.EntryGiven(h.ctx, 1); !errors.Is(err, ErrEvicted) {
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

func TestRetiredEvictionRetriesAfterAReadReleasesTheLock(t *testing.T) {
	h := newHarness(t)
	h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
	h.m.Wait()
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
	select {
	case <-retry:
	case <-time.After(time.Second):
		t.Fatal("eviction was not retried after the reader released the lock")
	}
}
