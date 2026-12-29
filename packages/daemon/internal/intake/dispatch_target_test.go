package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const anotherRepositorysSubject = "notifications.github.elsewhere.other.pr.1"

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
			position, err := consumers.DispatchPosition(ctx)
			if err != nil {
				t.Fatalf("DispatchPosition: %v", err)
			}
			if got := position.Reached(target); got != tc.want || position.Idle {
				t.Errorf("DispatchPosition = %+v: reached the target %d = %t, want %t from a busy consumer", position, target, got, tc.want)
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

func TestADispatchTargetThatIsNotReadIsNotKnown(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 1 {
		t.Fatalf("control: DispatchTarget = %d, %v beside filters that are empty, want 1", target, err)
	}
	probe := jetstream.ConsumerConfig{Name: dispatchConsumerName(spec.Project) + "-probe-leader", Description: "a probe that never ends",
		AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour}
	testwait.Eventually(t, "the target's probe to end, so that another takes its name", func() bool {
		_, err := stream.CreateConsumer(ctx, probe)
		return err == nil
	})
	if target, err := consumers.DispatchTarget(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("DispatchTarget = %d, %v while its probe gets no answer, want no target and the read's bound", target, err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if target, err := consumers.DispatchTarget(stopped); !errors.Is(err, context.Canceled) {
		t.Errorf("DispatchTarget = %d, %v at the daemon's stop, want it canceled", target, err)
	}
}

func TestADispatchTargetIsAMessageThatNATSCannotRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server, url := testnats.StartInProcess(t)
	conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage}); err != nil {
		t.Fatal(err)
	}
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	rank, issue, foreign := []byte(`{"of":"the ranks"}`), []byte(`{"of":"an issue"}`), []byte(`{"of":"somebody else"}`)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", issue)
	publish(t, js, projectEventSubject(spec.Project, projectRankEventTypes[0]), rank)
	publish(t, js, anotherRepositorysSubject, foreign)
	for _, state := range []struct {
		name    string
		flipped [][]byte
	}{
		{name: "every message can be read"},
		{name: "the issue's event cannot be read, and a later one of its own can", flipped: [][]byte{issue}},
		{name: "no message can be read", flipped: [][]byte{rank, foreign}},
		{name: "every message can be read again", flipped: [][]byte{issue, rank, foreign}},
	} {
		if len(state.flipped) > 0 {
			before := conn.Stats().Reconnects
			server.FlipStored(t, notificationStream, state.flipped...)
			testwait.Until(t, "the client to reconnect after the server's restart", func() (uint64, bool) {
				reconnects := conn.Stats().Reconnects
				return reconnects, reconnects > before && conn.IsConnected()
			})
		}
		if target, err := consumers.DispatchTarget(ctx); err != nil || target != 2 {
			t.Errorf("%s: DispatchTarget = %d, %v, want 2", state.name, target, err)
		}
	}
}

func TestADispatchTargetIsAnOpenEventThatTheFiltersNoLongerTake(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := specRedeliveringOnlyWhatIsNaked()
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	open := publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	durable, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	handled, err := durable.Next()
	if err != nil {
		t.Fatal(err)
	}
	if err := handled.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := durable.Next(); err != nil {
		t.Fatalf("take ACME's event and leave it open: %v", err)
	}
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.AckFloor.Stream != 1 || info.NumAckPending != 1 {
		t.Fatalf("UNKNOWN: the consumer has the ack floor %d and %d open, want 1 and the one of ACME", info.AckFloor.Stream, info.NumAckPending)
	}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(open.Sequence) {
		t.Errorf("DispatchTarget = %d, %v with an event open after the last one on the consumer's subjects, want the open event, %d", target, err, open.Sequence)
	}
}
