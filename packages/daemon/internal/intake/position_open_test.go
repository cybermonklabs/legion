package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABusyDispatchConsumerReachedATargetOnceItHandledWhatTheStreamHeldThen(t *testing.T) {
	t.Parallel()
	const target, later = 2, 3
	for _, tc := range []struct {
		name     string
		foreign  uint64
		waiting  []uint64
		restart  bool
		midAck   bool
		wantHeld []uint64
		want     bool
	}{
		{name: "a later event fails and no event of the consumer is last", foreign: 2, waiting: []uint64{later}, wantHeld: []uint64{later}, want: true},
		{name: "a later event fails and an event of the consumer is last", foreign: 1, waiting: []uint64{later}, wantHeld: []uint64{later}, want: true},
		{name: "an event below the target fails", foreign: 2, waiting: []uint64{1}, wantHeld: []uint64{1}},
		{name: "the event at the target fails", foreign: 1, waiting: []uint64{target}, wantHeld: []uint64{target}},
		{name: "an earlier process left an event open and a later one fails", foreign: 2, waiting: []uint64{1, later}, restart: true, wantHeld: []uint64{later}},
		{name: "an earlier process left an event open and a later one is between its ack and its end", foreign: 2, waiting: []uint64{1}, restart: true, midAck: true, wantHeld: []uint64{later}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js, stream := testJetStream(t)
			pool, feed := migratedPool(t), newDispatchFeed()
			spec := specRedeliveringOnlyWhatIsNaked()
			spec.ReadDispatchEvent = feed.read
			durable := dispatchConsumerName(spec.Project)
			key := func(seq uint64) string { return fmt.Sprintf("CAPTURE-%d", seq) }
			var calls atomic.Int32
			handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				defer calls.Add(1)
				issue, _ := fact.namedIssue()
				if slices.ContainsFunc(tc.waiting, func(seq uint64) bool { return key(seq) == issue }) {
					return Result{}, &RetryLater{After: time.Hour, Waiting: true, Err: errors.New("this event waits an hour")}
				}
				return Result{}, nil
			})
			consumers := openLagConsumers(t, js, pool, spec)
			for seq := uint64(1); seq <= target; seq++ {
				if seq == tc.foreign {
					publish(t, js, anotherRepositorysSubject, []byte(`{}`))
				} else {
					publishIssueEvent(t, js, feed, key(seq), int(seq))
				}
			}
			if got, err := consumers.DispatchTarget(ctx); err != nil || got != target {
				t.Fatalf("control: DispatchTarget = %d, %v; want %d", got, err, target)
			}
			acknowledgedBut := func(waiting int, last uint64) {
				t.Helper()
				testwait.Eventually(t, fmt.Sprintf("everything through event %d acknowledged but %d", last, waiting), func() bool {
					info := consumerInfo(t, stream, durable)
					return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == waiting
				})
			}
			stop := runConsumers(t, consumers, handler)
			defer func() { stop() }()
			before := uint64(target)
			if tc.foreign == target {
				before = 1
			}
			acknowledgedBut(len(slices.DeleteFunc(slices.Clone(tc.waiting), func(seq uint64) bool { return seq == later })), before)
			if tc.restart {
				testwait.Eventually(t, "the event of before the restart handled", func() bool { return calls.Load() == 1 })
				stop()
				awaitHeld(t, laneNamed(t, consumers, durable).progress, "the nak before the restart", 1)
				consumers = openLagConsumers(t, js, pool, spec)
			}
			ended := make(chan struct{})
			release := sync.OnceFunc(func() { close(ended) })
			defer release()
			if tc.midAck {
				consumers.replaceLane(durable, standInAcks{Consumer: laneNamed(t, consumers, durable).consumer, ack: func(message jetstream.Msg) error {
					err := message.Ack()
					<-ended
					return err
				}})
			}
			if tc.restart {
				stop = runConsumers(t, consumers, handler)
				defer release()
			}
			publishIssueEvent(t, js, feed, key(later), later)
			awaitHeld(t, laneNamed(t, consumers, durable).progress, "the last event", tc.wantHeld...)
			acknowledgedBut(len(tc.waiting), later)
			for name, read := range map[string]func(context.Context) (DispatchConsumerPosition, error){
				"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
			} {
				position, err := read(ctx)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := position.Reached(target); got != tc.want || position.Idle {
					t.Errorf("%s = %+v: reached the target %d = %t, want %t from a busy consumer", name, position, target, got, tc.want)
				}
			}
		})
	}
}
