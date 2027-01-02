package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

type laterOutcome struct {
	value int
	err   error
}

func startAtOnce(work func()) bool {
	go work()
	return true
}

func askLater(ctx context.Context, shared *LaterRead[int], read func() (int, error)) <-chan laterOutcome {
	got := make(chan laterOutcome, 1)
	go func() {
		value, err := shared.Get(ctx, startAtOnce, read)
		got <- laterOutcome{value, err}
	}()
	synctest.Wait()
	return got
}

// Faults: a caller that joins the read that runs (it gets 1), a read for each caller (the count), and a caller whose leaving
// takes the answer from the others.
func TestCallersThatAskWhileAReadRunsShareTheNextOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var shared LaterRead[int]
		reads, release := 0, make(chan struct{})
		read := func() (int, error) {
			reads++
			value := reads
			<-release
			return value, nil
		}
		first := askLater(t.Context(), &shared, read)
		leaving, leave := context.WithCancel(t.Context())
		left := askLater(leaving, &shared, read)
		var later []<-chan laterOutcome
		for range 5 {
			later = append(later, askLater(t.Context(), &shared, read))
		}
		leave()
		if got := <-left; !errors.Is(got.err, context.Canceled) {
			t.Errorf("the caller whose context ended got %+v, want %v", got, context.Canceled)
		}
		release <- struct{}{}
		if got := <-first; got != (laterOutcome{value: 1}) {
			t.Errorf("the first caller got %+v, want the first read's answer", got)
		}
		release <- struct{}{}
		for index, answer := range later {
			if got := <-answer; got != (laterOutcome{value: 2}) {
				t.Errorf("caller %d, who asked while the first read ran, got %+v, want the second read's answer", index, got)
			}
		}
		synctest.Wait()
		if reads != 2 {
			t.Errorf("%d callers took %d reads, want 2", len(later)+2, reads)
		}
		again := askLater(t.Context(), &shared, read)
		release <- struct{}{}
		if got := <-again; got != (laterOutcome{value: 3}) {
			t.Errorf("a caller that asked after both reads got %+v, want a third read's answer", got)
		}
	})
}

// Fault: an error that stays for callers who ask after the read that gave it.
func TestAFailedSharedReadFailsOnlyThoseWhoWaitedForIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var shared LaterRead[int]
		broken := errors.New("no connection")
		if _, err := shared.Get(t.Context(), startAtOnce, func() (int, error) { return 0, broken }); !errors.Is(err, broken) {
			t.Errorf("the caller of a read that failed got %v, want %v", err, broken)
		}
		synctest.Wait()
		if value, err := shared.Get(t.Context(), startAtOnce, func() (int, error) { return 7, nil }); value != 7 || err != nil {
			t.Errorf("the next caller got %d, %v, want 7", value, err)
		}
	})
}

// Faults: a refused start that leaves its caller, or the next one, to wait for a read that nobody runs, and a refused read that
// runs all the same.
func TestASharedReadThatMayNotStartAnswersAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var shared LaterRead[int]
		reads := 0
		read := func() (int, error) {
			reads++
			return reads, nil
		}
		refuse := func(func()) bool { return false }
		for range 2 {
			if value, err := shared.Get(t.Context(), refuse, read); value != 0 || !errors.Is(err, ErrShuttingDown) {
				t.Errorf("a caller whose read may not start got %d, %v, want %v", value, err, ErrShuttingDown)
			}
		}
		if value, err := shared.Get(t.Context(), startAtOnce, read); value != 1 || err != nil {
			t.Errorf("the caller after the refused ones got %d, %v, want the first read's answer", value, err)
		}
	})
}
