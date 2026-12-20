package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

//nolint:paralleltest // the newer launch's record must return within a second of real time, which the load of the package's parallel tests on a 4-CPU runner can take from a call that does not wait.
func TestStartFailureRetryDoesNotBlockANewerLaunch(t *testing.T) {
	var calls atomic.Int32
	inRetry, release := make(chan struct{}), make(chan struct{})
	write := func(ctx context.Context, _ claim.Token, _ supervise.StartObligation, generation uint64, _ string) (bool, error) {
		switch calls.Add(1) {
		case 1:
			return false, errors.New("store unavailable")
		case 2:
			close(inRetry)
			select {
			case <-release:
				return false, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		default:
			return generation == 2, nil
		}
	}
	q := newStartFailureQueue(write, time.Millisecond)
	identity := supervise.StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 1, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 5}
	if _, err := q.record(context.Background(), "legion-legion-legion-208-tester", identity, 1, "real failure"); err == nil {
		t.Fatal("the unavailable store appeared to record the first failure")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); q.run(ctx) }()
	select {
	case <-inRetry:
	case <-time.After(5 * time.Second):
		t.Fatal("the pending failure was not retried")
	}
	newer := make(chan error, 1)
	go func() {
		_, err := q.record(context.Background(), "legion-legion-legion-208-tester", identity, 2, "newer failure")
		newer <- err
	}()
	select {
	case err := <-newer:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("an older retry blocked the newer launch")
	}
	close(release)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retry worker did not stop")
	}
}

func TestStartFailureCrashBeforePersistenceIsUnknown(t *testing.T) {
	t.Parallel()
	var stored atomic.Int32
	write := func(context.Context, claim.Token, supervise.StartObligation, uint64, string) (bool, error) {
		return false, errors.New("store unavailable")
	}
	q := newStartFailureQueue(write, time.Millisecond)
	identity := supervise.StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 1, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 5}
	if _, err := q.record(context.Background(), "legion-legion-legion-208-tester", identity, 1, "actual failure"); err == nil {
		t.Fatal("the failed write was reported durable")
	}
	// A process restart has a new memory queue; without a committed store write the honest result
	// is unknown, never a fabricated or inherited error.
	fresh := newStartFailureQueue(func(context.Context, claim.Token, supervise.StartObligation, uint64, string) (bool, error) {
		stored.Add(1)
		return true, nil
	}, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fresh.run(ctx)
	if stored.Load() != 0 {
		t.Fatal("a fresh process invented a failure record")
	}
}
