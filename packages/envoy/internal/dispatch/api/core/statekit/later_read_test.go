package statekit

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/messagekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/recoverykit"
)

type laterOutcome struct {
	value int
	err   error
}

// askLater returns once the call waits for its answer.
func askLater(ctx context.Context, shared *messagekit.LaterRead[int], server *ServerReadWorkersState, read func() (int, error)) <-chan laterOutcome {
	got := make(chan laterOutcome, 1)
	go func() {
		value, err := shared.Get(ctx, &server.ReadWork, read)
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
		var shared messagekit.LaterRead[int]
		var server ServerReadWorkersState
		reads, release := 0, make(chan struct{})
		read := func() (int, error) {
			reads++
			value := reads
			<-release
			return value, nil
		}
		first := askLater(t.Context(), &shared, &server, read)
		leaving, leave := context.WithCancel(t.Context())
		left := askLater(leaving, &shared, &server, read)
		var later []<-chan laterOutcome
		for range 5 {
			later = append(later, askLater(t.Context(), &shared, &server, read))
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
		again := askLater(t.Context(), &shared, &server, read)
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
		var shared messagekit.LaterRead[int]
		var server ServerReadWorkersState
		broken := errors.New("no connection")
		if _, err := shared.Get(t.Context(), &server.ReadWork, func() (int, error) { return 0, broken }); !errors.Is(err, broken) {
			t.Errorf("the caller of a read that failed got %v, want %v", err, broken)
		}
		synctest.Wait()
		if value, err := shared.Get(t.Context(), &server.ReadWork, func() (int, error) { return 7, nil }); value != 7 || err != nil {
			t.Errorf("the next caller got %d, %v, want 7", value, err)
		}
	})
}

// Faults: a read that the stopping server does not wait for, and a stop that leaves those who wait for the next read without an
// answer.
func TestAStopWaitsForTheSharedReadsThatCallersWaitFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var shared messagekit.LaterRead[int]
		var server ServerReadWorkersState
		reads, release := 0, make(chan struct{})
		read := func() (int, error) {
			reads++
			value := reads
			<-release
			return value, nil
		}
		callers := []<-chan laterOutcome{askLater(t.Context(), &shared, &server, read), askLater(t.Context(), &shared, &server, read)}
		server.ReadWork.Stop()
		stopped := make(chan struct{})
		go func() {
			server.ReadWork.Wait()
			close(stopped)
		}()
		for index, caller := range callers {
			synctest.Wait()
			select {
			case <-stopped:
				t.Errorf("the stop was over while read %d ran", index+1)
			default:
			}
			release <- struct{}{}
			if got := <-caller; got != (laterOutcome{value: index + 1}) {
				t.Errorf("caller %d got %+v, want the answer of read %d", index, got, index+1)
			}
		}
		<-stopped
	})
}

// Faults: a caller that waits for a read that a stop refused, and one that a refused call before it left to wait.
func TestACallerWhoAsksAfterAStopIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var shared messagekit.LaterRead[int]
		var server ServerReadWorkersState
		server.ReadWork.Stop()
		for range 2 {
			ctx, leave := context.WithCancel(t.Context())
			got := askLater(ctx, &shared, &server, func() (int, error) { return 7, nil })
			leave()
			if outcome := <-got; !errors.Is(outcome.err, recoverykit.ErrShuttingDown) {
				t.Errorf("a caller after the stop got %+v, want %v", outcome, recoverykit.ErrShuttingDown)
			}
		}
	})
}
