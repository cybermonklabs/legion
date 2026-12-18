package requestwake

import (
	"fmt"
	"sync"
	"testing"
)

func TestRegistrySubscriptions(t *testing.T) {
	t.Parallel()
	var r Registry
	t.Run("unknown_id", func(t *testing.T) {
		r.Notify("unknown")
		if len(r.waiters) != 0 {
			t.Fatal("an unknown id retained an entry")
		}
	})
	t.Run("register_notify_coalesce_unregister", func(t *testing.T) {
		wake, unregister := r.Register("one")
		if cap(wake) != 1 || len(wake) != 0 {
			t.Fatalf("new wake: capacity %d, queued %d; want 1, 0", cap(wake), len(wake))
		}
		r.Notify("other")
		if len(wake) != 0 {
			t.Fatal("another id woke this waiter")
		}
		r.Notify("one")
		r.Notify("one")
		if len(wake) != 1 {
			t.Fatalf("duplicate hints queued %d wakes, want one", len(wake))
		}
		<-wake
		r.Notify("one")
		<-wake
		unregister()
		unregister()
		r.Notify("one")
		if len(wake) != 0 || len(r.waiters) != 0 {
			t.Fatal("unregister left a subscription behind")
		}
	})
	t.Run("many_waiters", func(t *testing.T) {
		first, removeFirst := r.Register("shared")
		second, removeSecond := r.Register("shared")
		removeFirst()
		r.Notify("shared")
		if len(first) != 0 || len(second) != 1 {
			t.Fatal("removing one waiter removed or signalled the wrong subscription")
		}
		removeSecond()
		if len(r.waiters) != 0 {
			t.Fatal("the last waiter left an entry behind")
		}
		wakes := make([]<-chan struct{}, 128)
		for i := range wakes {
			wake, remove := r.Register("crowded")
			defer remove()
			wakes[i] = wake
		}
		r.Notify("crowded")
		r.Notify("crowded")
		for i, wake := range wakes {
			if len(wake) != 1 {
				t.Fatalf("waiter %d on the same id lost its wake", i)
			}
		}
	})
	t.Run("distinct_1000", func(t *testing.T) {
		wakes := make([]<-chan struct{}, 1000)
		for i := range wakes {
			wake, remove := r.Register(fmt.Sprint(i))
			defer remove()
			wakes[i] = wake
		}
		for i := range wakes {
			r.Notify(fmt.Sprint(i))
		}
		for i, wake := range wakes {
			if len(wake) != 1 {
				t.Fatalf("id %d lost its wake", i)
			}
		}
	})
	if len(r.waiters) != 0 {
		t.Fatal("subscriptions leaked")
	}
}

func TestRegistryConcurrentCleanup(t *testing.T) {
	t.Parallel()
	var r Registry
	var work sync.WaitGroup
	for range 32 {
		work.Go(func() {
			for range 1000 {
				wake, remove := r.Register("same")
				r.Notify("same")
				select {
				case <-wake:
				default:
					t.Error("a registered waiter missed its notification")
				}
				remove()
				remove()
				r.Notify("unknown")
			}
		})
	}
	work.Wait()
	if len(r.waiters) != 0 {
		t.Fatal("concurrent unregister left entries behind")
	}
}
