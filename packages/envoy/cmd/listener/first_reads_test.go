package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type firstReads func(ctx context.Context) error

func (read firstReads) AwaitFirstReads(ctx context.Context) error { return read(ctx) }

func TestTheV1RoutesWaitForTheFirstReadsAndAtMostThirtySeconds(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		given time.Duration
		warns int
	}{
		"the reads come":   {given: 29 * time.Second},
		"the reads do not": {given: 30 * time.Second, warns: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now, logs, read := clocktest.New(time.Now()), &logtest.Buffer{}, make(chan struct{})
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				awaitFirstReads(t.Context(), now, firstReads(func(ctx context.Context) error {
					select {
					case <-read:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}), logging.NewWithWriter("test-machine", logs))
			}()
			now.AwaitArmed(t, "the wait", 1)
			now.Advance(row.given)
			if row.warns == 0 {
				select {
				case <-ended:
					t.Fatal("the wait ended before its thirty seconds and before the reads")
				default:
				}
				close(read)
			}
			testwait.Receive(t, "the end of the wait", ended)
			if got := strings.Count(logs.String(), "opens the /v1 routes before"); got != row.warns {
				t.Fatalf("%d warnings, want %d: %s", got, row.warns, logs.String())
			}
		})
	}
}
