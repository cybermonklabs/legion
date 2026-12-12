package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorOwnerRepairRunsImmediatelyAndRetriesOnTheNextMinute(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ticks := clocktest.New(start)
	logs := &storetest.LockedLog{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	calls := make(chan int, 3)
	attempt := 0
	repair := func(_ context.Context, limit int) (int, error) {
		attempt++
		calls <- limit
		if attempt == 1 {
			return 0, errors.New("repair test failure")
		}
		return 7, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorOwnerRepairOn(ctx, ticks, logger, database.Pool, repair)
	}()
	if limit := testwait.Receive(t, "the immediate repair attempt", calls); limit <= 0 || limit > 1000 {
		t.Fatalf("repair batch limit = %d, want a positive bounded limit", limit)
	}
	first := start.Add(time.Minute)
	ticks.AwaitArmedAt(t, "the retry after the failed repair", first)
	if !strings.Contains(logs.String(), "repair test failure") || !strings.Contains(logs.String(), "meaning vector owner repair") {
		t.Fatalf("repair error not named in log: %s", logs.String())
	}
	ticks.Set(first.Add(-time.Nanosecond))
	select {
	case <-calls:
		t.Fatal("repair retried before the minute elapsed")
	default:
	}
	ticks.Set(first)
	if limit := testwait.Receive(t, "the next repair attempt", calls); limit <= 0 || limit > 1000 {
		t.Fatalf("repair batch limit = %d, want a positive bounded limit", limit)
	}
	ticks.AwaitArmedAt(t, "the next tick after the successful repair", first.Add(time.Minute))
	if !strings.Contains(logs.String(), "count=7") {
		t.Fatalf("the processed count was not logged: %s", logs.String())
	}
	cancel()
	testwait.Receive(t, "the repair loop to stop", done)
}

func TestMeaningVectorOwnerRepairReportsUnknownActivityAsWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		wantLevel string
	}{
		{"activity unknown", fmt.Errorf("activity check: %w", store.ErrMeaningVectorOwnerRepairStatisticsUnavailable), "WARN"},
		{"other failure", errors.New("database failure"), "ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			ticks := clocktest.New(start)
			logs := &storetest.LockedLog{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				runMeaningVectorOwnerRepairOn(ctx, ticks, slog.New(slog.NewTextHandler(logs, nil)), database.Pool, func(context.Context, int) (int, error) {
					return 0, tc.err
				})
			}()
			ticks.AwaitArmedAt(t, "the tick after the failed repair", start.Add(time.Minute))
			cancel()
			testwait.Receive(t, "the repair loop to stop", done)
			lines := logs.Lines("dispatch: meaning vector owner repair failed")
			if strings.Count(lines, "level="+tc.wantLevel) != 1 || strings.Count(lines, "meaning vector owner repair failed") != 1 {
				t.Fatalf("repair failure log = %q, want one %s line", lines, tc.wantLevel)
			}
		})
	}
}

func TestMeaningVectorOwnerRepairSkipsHeldLeaseAndRunsAfterRelease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	taken, release := make(chan struct{}), make(chan struct{})
	releaseHolder := sync.OnceFunc(func() { close(release) })
	defer releaseHolder()
	held := make(chan bool, 1)
	go func() {
		held <- duty.Exclusive(ctx, nil, other.Pool, meaningVectorOwnerRepairLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other process to hold the repair lease", taken)
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	ticks := clocktest.New(start)
	calls := make(chan int, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorOwnerRepairOn(ctx, ticks, nil, database.Pool, func(_ context.Context, limit int) (int, error) {
			calls <- limit
			return 0, nil
		})
	}()
	first := start.Add(time.Minute)
	ticks.AwaitArmedAt(t, "the next tick after the held lease skipped the immediate pass", first)
	select {
	case <-calls:
		t.Fatal("repair ran while another process held its lease")
	default:
	}
	releaseHolder()
	if !testwait.Receive(t, "the holder to release its lease", held) {
		t.Fatal("the other process never held the lease")
	}
	ticks.Set(first)
	testwait.Receive(t, "the next tick to repair after the lease was released", calls)
	cancel()
	testwait.Receive(t, "the repair loop to stop", done)
}

func TestMeaningVectorOwnerRepairCancelsAnInFlightPass(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ticks := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started, done := make(chan struct{}), make(chan struct{})
	logs := &storetest.LockedLog{}
	go func() {
		defer close(done)
		runMeaningVectorOwnerRepairOn(ctx, ticks, slog.New(slog.NewTextHandler(logs, nil)), database.Pool, func(ctx context.Context, _ int) (int, error) {
			close(started)
			<-ctx.Done()
			return 0, ctx.Err()
		})
	}()
	testwait.Receive(t, "the repair pass to start", started)
	cancel()
	testwait.Receive(t, "the cancelled repair loop to stop", done)
	if strings.Contains(logs.String(), "meaning vector owner repair failed") {
		t.Fatalf("cancellation was logged as a repair failure: %s", logs.String())
	}
}
