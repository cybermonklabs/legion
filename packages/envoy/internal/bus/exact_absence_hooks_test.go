//go:build testhooks

package bus_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnUnansweredExactSequenceRequestIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		targets       []bus.SequenceTarget
		detailed      bool
	}{
		{"the first exact GET", "$JS.API.STREAM.MSG.GET." + bus.Stream, []bus.SequenceTarget{{Sequence: 3}, {Sequence: 5}}, false},
		{"the final detailed stream info", "$JS.API.STREAM.INFO." + bus.Stream, []bus.SequenceTarget{{Sequence: 2}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stream := newExactAbsenceStream(t)
			fake := bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
			relay, client := stream.clientThrough(t, row.subject, nil, bus.WithClock(fake), bus.WithStreamSubjectsRefresh(time.Hour))
			bus.AwaitClientTimers(t, client, fake)
			waiting := make(chan struct{}, 1)
			bus.SetReplyWaitBegins(t, client, func() {
				if relay.Sent() == 1 {
					select {
					case waiting <- struct{}{}:
					default:
					}
				}
			})
			relay.Arm(1)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			ended := make(chan []bus.SequenceResult, 1)
			idle := fake.Armed()
			started := time.Now()
			go func() { ended <- client.ReadSequencePresence(ctx, bus.Stream, stream.binding(false), row.targets) }()
			testnats.AwaitSent(t, relay, 1, "the batch's "+row.name+", which the relay drops", ended)
			testwait.Receive(t, "the dropped request to begin its reply wait", waiting)
			waits := clocktest.ArmedSince(idle, fake.Armed())
			moved := 2 * bus.LeaderReadTry
			for _, at := range waits {
				moved = max(moved, at.Sub(fake.Now()))
			}
			fake.Advance(moved)
			if slices.ContainsFunc(waits, func(at time.Time) bool { return !at.After(fake.Now()) }) {
				testnats.AwaitSent(t, relay, 2, "the batch, once the clock passed every wait it armed on "+row.name, ended)
			}
			cancel()
			results := testwait.Receive(t, "the batch to end once its context ended", ended)
			for _, result := range results {
				if result.Presence != bus.SequenceUnknown || !errors.Is(result.Err, context.Canceled) {
					t.Errorf("after %s went unanswered, sequence %d answered %+v after %s; want it unresolved with the end of the batch's context as its cause", row.name, result.Sequence, result, time.Since(started).Round(time.Millisecond))
				}
			}
			if sent := relay.Sent(); sent != 1 {
				t.Errorf("the batch sent %d of %s with the clock moved %s past it, want 1: an unanswered request is not asked again", sent, row.name, moved)
			}
			if row.detailed {
				if got := stream.info.Detailed(); got != 0 {
					t.Errorf("the batch had %d detailed snapshots answered, want none", got)
				}
			}
		})
	}
}
