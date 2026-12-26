package main

import (
	"context"
	"io"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // Occupies every binary-wide proof slot.
func TestRetryProofSlotsBoundRunsAcrossCheckers(t *testing.T) {
	c, target := runtimeTarget(t, "proof_slots", "select 1;\n")
	ctx, cancel := context.WithCancel(judgingContext(t))
	defer cancel()
	entered := make(chan struct{}, 6)
	results := make(chan runResult, 6)
	for range 6 {
		worker := checkerOn(t, c.server, io.Discard)
		go func() {
			var once sync.Once
			results <- worker.run(ctx, target, runOptions{Kind: "retry proof", ExpectRetries: true,
				ObserveForTest: func(ctx context.Context, conn *pgx.Conn, scope observerScope, probes []int32, droppedOID uint32) (observation, error) {
					sample, err := observe(ctx, conn, scope, probes, droppedOID)
					if err != nil {
						return sample, err
					}
					once.Do(func() { entered <- struct{}{} })
					<-ctx.Done()
					return sample, ctx.Err()
				}})
		}()
	}
	t.Cleanup(func() {
		cancel()
		for range 6 {
			run := testwait.Receive(t, "each cancelled proof's cleanup", results)
			if run.Retried || len(run.Failures) == 0 {
				t.Errorf("an observer-cancelled proof counted as coverage: %+v", run)
			}
		}
	})
	for range 6 {
		testwait.Receive(t, "six independent checkers to enter their proof runs", entered)
	}
	select {
	case proofRuns <- struct{}{}:
		<-proofRuns
		t.Fatal("a seventh checker could acquire a slot while six checkers still hold theirs")
	default:
	}
	synctest.Test(t, func(t *testing.T) {
		slots := make(proofSlots, cap(proofRuns))
		for range 6 {
			if err := slots.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		entered := make(chan error, 1)
		go func() { entered <- slots.acquire(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-entered:
			t.Fatalf("the live seventh contender passed six occupied slots: %v", err)
		default:
		}
		<-slots
		if err := <-entered; err != nil {
			t.Fatalf("the seventh contender did not enter after one slot opened: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() { entered <- slots.acquire(ctx) }()
		synctest.Wait()
		select {
		case err := <-entered:
			t.Fatalf("a live contender did not wait on the full pool: %v", err)
		default:
		}
		cancel()
		if err := <-entered; err != context.Canceled {
			t.Errorf("the queued contender returned %v, want context.Canceled", err)
		}
	})
}
