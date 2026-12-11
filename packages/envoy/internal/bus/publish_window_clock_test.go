package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A publish's window that the bus arms on its client's clock (WithClock) ends when that clock
// fires its timer at the window's end, is read only through that end, and ends the publish's
// flush there, while the deadline a context reports is a moment of the wall clock and is read on
// the wall clock. A context cannot carry the window's end as a deadline: a clocktest.Fake's
// deadline context reports its parent's deadline and never its own, and clock.WithShownDeadline
// shows a context with none a deadline some 292 years on, on the wall clock. So
// StartRequestStoredTo and PublishCoreContext arm the window as a context of the client's clock and
// tell the publish that it is one, whose flush then waits on that context; a flush that read only
// the deadline the context shows would be given those 292 years, and would not end while the
// server does not answer, and a check that read the caller's wall deadline on the client's clock,
// or the window's end by that clock's present, would refuse a live publish. Each subtest runs at
// once with the others, on a client of its own whose clock is a clocktest.Fake that nothing but the
// subtest moves before the test's give-up (bus.MovedAtTheGiveUp), built through
// ConnectLettingRetries, so a window there ends where the subtest moves the fake and nowhere else:
//   - a forward's flush ends at its window on the client's clock: on a server of the subtest's own
//     whose traffic it freezes (testnats.Server.Freeze), so the client's connection stays up and
//     the flush's PING goes unanswered, StartRequestStoredTo arms the forward's window on the fake
//     and publishes. The subtest waits until the call's goroutine waits in nats.go's
//     FlushWithContext, the flush's wait on the window's context, read off its trace
//     (goroutinetest), with the window's end pending on the fake, reading the call's answer at each
//     reading, so a call that returned first fails it at once and prints its answer
//     (failIfReturned); then it moves the fake to the window's end, which fires the window's
//     timer. The call answers the flush's error, `bus: flush publish to "<subject>": context
//     deadline exceeded`, which wraps context.DeadlineExceeded and is not
//     ErrWindowEndedBeforePublish: the forward was published, and only its flush ran out. The
//     window, 4 s, ends before the client's life check's first period (10 s), so the move fires no
//     other timer of the client's;
//   - a core publish's flush ends at its bound on the client's clock: the same, with
//     PublishCoreContext under a context with no deadline, whose bound, publishBound (5 s), is armed
//     on the fake;
//   - a live publish under a caller's wall deadline is published with the client's clock past that
//     deadline: the client's fake stands two hours on, and the caller's deadline is an hour on the
//     wall clock, the bound under test, which nothing here reaches. PublishCoreContext reads that
//     deadline on the wall clock, where it is ahead, and its own bound through the bound's context,
//     which the fake has not ended, so it publishes, the server confirms the publish, and the
//     subtest's subscriber on the same account of the package's shared server (testnats.URL)
//     receives it. A read of the caller's deadline on the fake would find it an hour spent, and
//     refuse the publish as ErrWindowEndedBeforePublish;
//   - a live publish's bound on a held clock reads open however long ago it was armed: the
//     client's clock is clocktest.Held, whose present follows the wall clock while its timers fire
//     only as the subtest moves it, which it never does, so the bound never ends; the caller's
//     deadline is an hour on the wall clock, the bound under test, which nothing here reaches. The
//     publish waits for a reconnect, on a server of the subtest's own that the subtest stops,
//     with its bound already armed: the reconnect wait's own tick (WithReconnectWaitTick) says so,
//     and holds the wait until the subtest lets it go. The subtest steps the held clock's present
//     half an hour on (StepWall), far past the bound, which fires no timer, starts the server
//     again, subscribes, and lets the wait go. The publish reads its bound open through the bound's
//     context, which nothing has ended, publishes, the server confirms the publish, and the
//     subscriber receives it. A read of the bound by the held clock's present would find it spent
//     half an hour before, and refuse the publish as ErrWindowEndedBeforePublish.
//
// Each frozen server thaws in its subtest's cleanup, before the client closes. Each wait is the
// shared one's (testwait), with no span of the subtest's own.
func TestAPublishWindowOnTheClientsClockIsReadThereAndEndsItsFlushThere(t *testing.T) {
	t.Parallel()
	t.Run("a forward's flush ends at its window on the client's clock", func(t *testing.T) {
		t.Parallel()
		const (
			subject = "publish-window.clock.forward"
			window  = 4 * time.Second
		)
		start := time.Now()
		fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
		client := frozenClockClient(t, fake)
		item := contracts.Envelope{EventID: "evt-publish-window-clock-forward", Topic: subject}
		err := awaitTheFlushsEnd(t, fake, start.Add(window), "StartRequestStoredTo", func() error {
			_, err := client.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.EventID, subject), window, bus.Keep{})
			return err
		})
		requireTheFlushsEnd(t, "StartRequestStoredTo", subject, err)
	})
	t.Run("a core publish's flush ends at its bound on the client's clock", func(t *testing.T) {
		t.Parallel()
		const subject = "publish-window.clock.core"
		start := time.Now()
		fake := bus.MovedAtTheGiveUp(t, clocktest.New(start))
		client := frozenClockClient(t, fake)
		item := contracts.Envelope{EventID: "evt-publish-window-clock-core", Topic: subject}
		err := awaitTheFlushsEnd(t, fake, start.Add(bus.PublishBound), "PublishCoreContext", func() error {
			return client.PublishCoreContext(context.Background(), subject, item)
		})
		requireTheFlushsEnd(t, "PublishCoreContext", subject, err)
	})
	t.Run("a live publish under a caller's wall deadline is published with the client's clock past it", func(t *testing.T) {
		t.Parallel()
		const subject = "publish-window.clock.ahead"
		uri := testnats.URL(t)
		fake := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now().Add(2*time.Hour)))
		client, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, bus.Answered(t, bus.WithClock(fake))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		received := subscribedTo(t, uri, subject)
		// The bound under test, not a wait: the caller's deadline, a moment of the wall clock an hour
		// on, which the client's clock has passed and the wall clock does not reach here.
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
		defer cancel()
		testwait.Returns(t, "PublishCoreContext under a wall deadline its client's clock has passed to return", func() {
			err = client.PublishCoreContext(ctx, subject, contracts.Envelope{EventID: "evt-publish-window-clock-ahead", Topic: subject})
		})
		if err != nil {
			t.Fatalf("PublishCoreContext under a caller's wall deadline an hour on, its client's clock two hours on, answered %v (ErrWindowEndedBeforePublish: %t), want it published", err, errors.Is(err, bus.ErrWindowEndedBeforePublish))
		}
		if _, err := received.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the subscriber received nothing of the publish that answered nil: %v", err)
		}
	})
	t.Run("a live publish's bound on a held clock reads open however long ago it was armed", func(t *testing.T) {
		t.Parallel()
		const (
			subject = "publish-window.clock.held"
			// How far the held clock's present is stepped once the bound is armed: far past the
			// bound (publishBound), and short of the caller's hour.
			step = 30 * time.Minute
		)
		server, uri := testnats.Start(t)
		held := bus.MovedAtTheGiveUp(t, clocktest.Held())
		waiting, letGo := make(chan struct{}, 1), make(chan struct{})
		release := sync.OnceFunc(func() { close(letGo) })
		client, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, bus.Answered(t, bus.WithClock(held), bus.WithReconnectWait(bus.ShortReconnectWait), bus.WithReconnectWaitTick(func() {
			select {
			case waiting <- struct{}{}:
			default:
			}
			<-letGo
		}))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		t.Cleanup(release)
		disconnected := make(chan struct{}, 1)
		client.AddDisconnectHook(func() {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		})
		server.Stop(t)
		testwait.Receive(t, "the client's disconnect hook once its server stopped", disconnected)

		// The bound under test, not a wait: the caller's deadline, a moment of the wall clock an hour
		// on, which the wall clock does not reach here.
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
		defer cancel()
		answered := make(chan error, 1)
		go func() {
			answered <- client.PublishCoreContext(ctx, subject, contracts.Envelope{EventID: "evt-publish-window-clock-held", Topic: subject})
		}()
		testwait.Until(t, "PublishCoreContext to wait for the reconnect, its bound armed on the held clock", func() (string, bool) {
			failIfReturned(t, "PublishCoreContext", "it waited for the reconnect", answered)
			select {
			case <-waiting:
				return "in the wait for the reconnect", true
			default:
				return "no pass of the wait for the reconnect yet", false
			}
		})
		held.StepWall(step)
		server.Start(t)
		received := subscribedTo(t, uri, subject)
		release()
		if err := testwait.Receive(t, "PublishCoreContext's answer once the server was back", answered); err != nil {
			t.Fatalf("PublishCoreContext under a caller's wall deadline an hour on, its bound on a held clock whose present stepped %s past the bound's arm, answered %v (ErrWindowEndedBeforePublish: %t), want it published", step, err, errors.Is(err, bus.ErrWindowEndedBeforePublish))
		}
		if _, err := received.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the subscriber received nothing of the publish that answered nil: %v", err)
		}
	})
}

// frozenClockClient is a client (Connect, through ConnectLettingRetries) of a server of the row's
// own, its clock fake (WithClock), closed when the row ends, whose JetStream requests wait to the
// test's give-up (bus.Answered). The server's traffic is frozen (testnats.Server.Freeze) until the
// row's cleanup thaws it, before the client closes: the client's connection stays up, and nothing
// the client sends is answered.
func frozenClockClient(t *testing.T, fake *clocktest.Fake) *bus.Client {
	t.Helper()
	server, uri := testnats.Start(t)
	client, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, bus.Answered(t, bus.WithClock(fake))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(server.Freeze(t))
	return client
}

// subscribedTo is a subscription to subject on a connection of the row's own to the server at uri
// (testnats.Connect), closed when the row ends, which the server holds once it returns: the
// subscription's connection is flushed within the shared wait (testnats.Context, which shows
// nats.go's flush a deadline even under -timeout 0).
func subscribedTo(t *testing.T, uri, subject string) *natsgo.Subscription {
	t.Helper()
	subscriber := testnats.Connect(t, uri)
	t.Cleanup(subscriber.Close)
	received, err := subscriber.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return received
}

// awaitTheFlushsEnd runs publish, the call that call names, on a goroutine of its own; waits until
// that goroutine waits in nats.go's FlushWithContext, the flush's wait on the window's context
// (flushingOnContext), with the window's end at end pending on fake, reading the call's answer at
// each reading, so a call that returned first fails t at once (failIfReturned); then moves fake to
// end, which fires the window's timer, and returns the call's answer.
func awaitTheFlushsEnd(t *testing.T, fake *clocktest.Fake, end time.Time, call string, publish func() error) error {
	t.Helper()
	answered := make(chan error, 1)
	calling := make(chan uint64, 1)
	go func() {
		calling <- goroutinetest.ID()
		answered <- publish()
	}()
	id := testwait.Receive(t, call+"'s goroutine to start", calling)
	testwait.Until(t, fmt.Sprintf("%s to wait in nats.go's FlushWithContext, its flush's wait on its window's context, with the window's end at %s pending on the fake (the last read is where its goroutine is, and what the fake holds)", call, end.Format(time.RFC3339Nano)), func() (string, bool) {
		failIfReturned(t, call, "its flush waited on its window's context", answered)
		where, flushing := flushingOnContext(id)
		armed := fake.Armed()
		return fmt.Sprintf("%s; pending on the fake: %v", where, armed), flushing && slices.ContainsFunc(armed, end.Equal)
	})
	fake.Set(end)
	return testwait.Receive(t, call+"'s answer once the fake reached its window's end", answered)
}

// flushingOnContext reports whether the goroutine numbered id (goroutinetest.ID) waits in nats.go's
// FlushWithContext, for the server's PONG or its context's end, read from one dump of every
// goroutine (goroutinetest.Traces), with where the goroutine is: its trace's header and its first
// frame below the runtime's, or that it has returned. It reads where the goroutine is, never how
// long it has been there.
func flushingOnContext(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if !strings.HasPrefix(trace, header) {
			continue
		}
		lines := strings.Split(trace, "\n")
		where := lines[0]
		for _, frame := range lines[1:] {
			if !strings.HasPrefix(frame, "\t") && !strings.HasPrefix(frame, "runtime.") {
				where += " " + frame
				break
			}
		}
		// The runtime prints the package path's last element with its dots escaped,
		// github.com/nats-io/nats%2ego, so the match is on the method and its receiver.
		return where, strings.HasPrefix(trace, header+"select") && strings.Contains(where, ".(*Conn).FlushWithContext(")
	}
	return "its goroutine has returned", false
}

// requireTheFlushsEnd fails t unless err, call's answer, is its flush's end at the window: the
// flush's error for subject, wrapping context.DeadlineExceeded, and not ErrWindowEndedBeforePublish,
// since the publish was made.
func requireTheFlushsEnd(t *testing.T, call, subject string, err error) {
	t.Helper()
	want := fmt.Sprintf("bus: flush publish to %q: %v", subject, context.DeadlineExceeded)
	if err == nil || err.Error() != want || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, bus.ErrWindowEndedBeforePublish) {
		t.Fatalf("%s answered %v once the fake reached its window's end, want its flush's end, %q, wrapping context.DeadlineExceeded and not ErrWindowEndedBeforePublish", call, err, want)
	}
}
