package duty

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// These rows are in package duty, not duty_test, because one of them (T-C2a) holds w.mu itself to
// order a Done and a Begin around a waiter's recheck. Each runs inside a synctest bubble, where
// synctest.Wait returns once every other goroutine of the bubble is blocked, so "Wait still
// blocks" is a state the row reads, not a window it times.

// waitIn runs Wait on a goroutine of its own, and returned closes once it has returned.
func waitIn(w *Work) (returned <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Wait()
	}()
	return done
}

// closeIn runs Close on a goroutine of its own, and returned closes once it has returned.
func closeIn(w *Work) (returned <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Close()
	}()
	return done
}

// requireBlocked fails unless returned is still open once the bubble has settled.
func requireBlocked(t *testing.T, call string, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
		t.Fatalf("%s returned while work was still running", call)
	default:
	}
}

// requireReturned fails unless returned is closed once the bubble has settled.
func requireReturned(t *testing.T, call string, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
	default:
		t.Fatalf("%s had not returned once no work was running", call)
	}
}

// ended is a context that has already ended.
func ended() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// requireRunning fails unless w counts work running, read through WaitContext on an ended
// context, which reads the count first.
func requireRunning(t *testing.T, w *Work, want bool) {
	t.Helper()
	err := w.WaitContext(ended())
	if running := err != nil; running != want {
		t.Fatalf("work running = %t (WaitContext on an ended context answered %v), want %t", running, err, want)
	}
}

func TestWorkBegunWhileAWaitWaitsIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if !w.Begin(1) {
			t.Fatal("Begin refused the first unit")
		}
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit while Wait waited")
		}
		w.Done()
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestWorkBegunFromZeroBeforeTheWaiterRechecksIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		// Under one hold of mu: the last unit ends, which closes idle and wakes the waiter, and a
		// new unit begins from zero before the waiter can take mu to read the count again.
		w.mu.Lock()
		w.doneLocked()
		if !w.beginLocked(1) {
			w.mu.Unlock()
			t.Fatal("beginLocked refused a unit from zero")
		}
		w.mu.Unlock()
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestAWaiterThatSawZeroReturnsAndLaterWorkStillCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		first := waitIn(&w)
		requireBlocked(t, "the first Wait", first)
		w.Done()
		requireReturned(t, "the first Wait", first)
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit after a Wait returned")
		}
		requireRunning(t, &w, true)
		second := waitIn(&w)
		requireBlocked(t, "the second Wait", second)
		w.Done()
		requireReturned(t, "the second Wait", second)
	})
}

func TestAWaitThatReturnedLeavesWorkFreeToBegin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Wait()
		w.Begin(1)
		w.Done()
		w.Wait()
		if w.Stopped() {
			t.Fatal("a Wait that returned stopped the work")
		}
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit after a Wait returned")
		}
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestStopRefusesLaterWorkAndLetsRunningWorkEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		w.Stop()
		if w.Begin(1) {
			t.Fatal("Begin counted a unit after Stop")
		}
		requireRunning(t, &w, true)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
		requireRunning(t, &w, false)
	})
}

func TestWorkBegunWhileCloseWaitsIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		returned := closeIn(&w)
		requireBlocked(t, "Close", returned)
		if w.Begin(1) {
			t.Fatal("Begin counted a unit while Close waited")
		}
		w.Done()
		requireReturned(t, "Close", returned)
	})
}

func TestBeginCountsAllOrNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if !w.Begin(3) {
			t.Fatal("Begin(3) refused three units before Stop")
		}
		for range 2 {
			w.Done()
			requireRunning(t, &w, true)
		}
		w.Done()
		requireRunning(t, &w, false)

		w.Stop()
		if w.Begin(3) {
			t.Fatal("Begin(3) counted three units after Stop")
		}
		requireRunning(t, &w, false)
	})
}

func TestWaitContextEndsWithItsContextAndLeavesNoWaiter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if err := w.WaitContext(ended()); err != nil {
			t.Fatalf("WaitContext with no work running on an ended context = %v, want nil", err)
		}
		w.Begin(1)
		ctx, cancel := context.WithCancel(context.Background())
		answered := make(chan error, 1)
		go func() { answered <- w.WaitContext(ctx) }()
		synctest.Wait()
		select {
		case err := <-answered:
			t.Fatalf("WaitContext answered %v while work ran and its context had not ended", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-answered:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("WaitContext answered %v once its context ended, want %v", err, context.Canceled)
			}
		default:
			t.Fatal("WaitContext had not returned once its context ended")
		}
		// The unit never ends. synctest.Test returns only once every goroutine of the bubble has
		// exited, so a waiter WaitContext left blocked on idle fails the row.
	})
}

func TestGoRunsCountedWorkAndRefusesAfterStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		started, release := make(chan struct{}), make(chan struct{})
		if !w.Go(func() { close(started); <-release }) {
			t.Fatal("Go refused work before Stop")
		}
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("Go had not run its work")
		}
		requireRunning(t, &w, true)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		close(release)
		requireReturned(t, "Wait", returned)

		w.Stop()
		ran := false
		if w.Go(func() { ran = true }) {
			t.Fatal("Go took work after Stop")
		}
		synctest.Wait()
		if ran {
			t.Fatal("Go ran work it refused")
		}
		requireRunning(t, &w, false)
	})
}

func TestStoppedReportsAStopAndCountsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if w.Stopped() {
			t.Fatal("Stopped = true before Stop")
		}
		w.Wait()
		w.Stop()
		if !w.Stopped() {
			t.Fatal("Stopped = false after Stop")
		}
		w.Wait()
		requireRunning(t, &w, false)
	})
}
