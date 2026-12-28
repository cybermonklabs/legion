package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABusyDispatchConsumerReachedItsTargetOnceItsOwnEventsOfThenAreHandled(t *testing.T) {
	t.Parallel()
	const later = 3
	for _, tc := range []struct {
		name    string
		foreign []uint64
		waiting []uint64
		restart bool
		dropped uint64
		target  int64
		want    bool
	}{
		{name: "a later event fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{later}, target: 1, want: true},
		{name: "a later event fails, and an event of its own was last", foreign: []uint64{1}, waiting: []uint64{later}, target: 2, want: true},
		{name: "a later event fails, and none of its own was stored", foreign: []uint64{1, 2}, waiting: []uint64{later}, target: 0, want: true},
		{name: "the last event of its own fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{1}, target: 1},
		{name: "the last event of its own fails", foreign: []uint64{1}, waiting: []uint64{2}, target: 2},
		{name: "an event before the last of its own fails", waiting: []uint64{1}, target: 2},
		{name: "an earlier process left an event open, and a later one fails", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, target: 1},
		{name: "an earlier process left an event open, and the server drops a later one in hand", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, dropped: later, target: 1},
		{name: "the server drops the open event before the target, and a later one fails", waiting: []uint64{1, later}, dropped: 1, target: 2, want: true},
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
			stop := runConsumers(t, consumers, handler)
			defer func() { stop() }()
			handled, open := 0, 0
			settled := func(last uint64) {
				t.Helper()
				testwait.Eventually(t, fmt.Sprintf("each event through %d handled or waiting", last), func() bool {
					info := consumerInfo(t, stream, durable)
					return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == open && int(calls.Load()) == handled
				})
			}
			send := func(seq uint64) {
				t.Helper()
				if slices.Contains(tc.foreign, seq) {
					publish(t, js, anotherRepositorysSubject, []byte(`{}`))
					return
				}
				publishIssueEvent(t, js, feed, key(seq), int(seq))
				handled++
				if slices.Contains(tc.waiting, seq) {
					open++
				}
				settled(seq)
			}
			for seq := uint64(1); seq < later; seq++ {
				send(seq)
			}
			target, err := consumers.DispatchTarget(ctx)
			if err != nil {
				t.Fatalf("DispatchTarget: %v", err)
			}
			if target != tc.target {
				t.Errorf("DispatchTarget = %d, want %d, the last event of the consumer's own", target, tc.target)
			}
			if tc.restart {
				stop()
				consumers = openLagConsumers(t, js, pool, spec)
				stop = runConsumers(t, consumers, handler)
			}
			send(later)
			if tc.dropped != 0 {
				if err := stream.DeleteMsg(ctx, tc.dropped); err != nil {
					t.Fatalf("drop message %d: %v", tc.dropped, err)
				}
				open--
				settled(later)
			}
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

func TestTheDispatchTargetFollowsTheFiltersOfTheRunningConsumer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), specRedeliveringOnlyWhatIsNaked())
	target := func() int64 {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil {
			t.Fatalf("DispatchTarget: %v", err)
		}
		return got
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	if got := target(); got != 1 {
		t.Fatalf("DispatchTarget = %d before the consumer reads ACME, want 1", got)
	}
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if got := target(); got != 2 {
		t.Fatalf("DispatchTarget = %d once the consumer reads ACME, want 2", got)
	}
}

func TestADispatchTargetThatIsNotReadIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	consumers.stream = unansweredFilter{Stream: consumers.stream, filter: projectEventSubject(spec.Project, projectRankEventTypes[1])}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 2 {
		t.Errorf("DispatchTarget = %d, %v with one filter's read unanswered, want the stream's last message, 2", target, err)
	}
	if !strings.Contains(logs.String(), "so a reconcile waits for the stream's last message") {
		t.Errorf("the log does not say what the reconcile waits for:\n%s", logs)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if target, err := consumers.DispatchTarget(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("DispatchTarget = %d, %v at the daemon's stop, want it canceled", target, err)
	}
}

type unansweredFilter struct {
	jetstream.Stream
	filter string
}

func (s unansweredFilter) GetLastMsgForSubject(ctx context.Context, subject string) (*jetstream.RawStreamMsg, error) {
	if subject == s.filter {
		return nil, context.DeadlineExceeded
	}
	return s.Stream.GetLastMsgForSubject(ctx, subject)
}
