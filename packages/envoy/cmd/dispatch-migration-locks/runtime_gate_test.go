package main

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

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
				ObserveForTest: func(ctx context.Context, conn *pgx.Conn, application string, probes []int32, droppedOID uint32) (observation, error) {
					sample, err := observe(ctx, conn, application, probes, droppedOID)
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
	cancelled, stop := context.WithCancel(judgingContext(t))
	stop()
	seventh := checkerOn(t, c.server, io.Discard).run(cancelled, target, runOptions{Kind: "seventh proof", ExpectRetries: true})
	if seventh.Database != "" || len(seventh.Children) != 0 || len(seventh.Failures) != 1 || !strings.Contains(seventh.Failures[0], context.Canceled.Error()) {
		t.Errorf("the seventh checker started resources outside the binary-wide proof limit: %+v", seventh)
	}
}
