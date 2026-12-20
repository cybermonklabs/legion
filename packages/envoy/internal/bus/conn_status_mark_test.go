package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnectWaitWatch reports each pass of a client's wait for a reconnect (ensureConnWithContext,
// WithReconnectWaitTick) on waited once armed: a row arms it only once the drop it makes is due, so
// no pass made before that, its fixture's or the client's own, reads as the row's call's.
type reconnectWaitWatch struct {
	armed  atomic.Bool
	waited chan struct{}
}

func newReconnectWaitWatch() *reconnectWaitWatch {
	return &reconnectWaitWatch{waited: make(chan struct{}, 1)}
}

func (w *reconnectWaitWatch) option() ConnectOption {
	return WithReconnectWaitTick(func() {
		if !w.armed.Load() {
			return
		}
		select {
		case w.waited <- struct{}{}:
		default:
		}
	})
}

// answerBeforeAnyWait returns the answer of a call made under a lock, read from answered, and fails
// the row when a pass of the client's wait for a reconnect comes first: the call's caller would
// hold its lock through that wait.
func answerBeforeAnyWait(t *testing.T, what string, answered <-chan error, waits *reconnectWaitWatch) error {
	t.Helper()
	type first struct {
		err    error
		waited bool
	}
	got := testwait.Until(t, fmt.Sprintf("an answer of %s, or a pass of its wait for the reconnect", what), func() (first, bool) {
		select {
		case err := <-answered:
			return first{err: err}, true
		case <-waits.waited:
			return first{waited: true}, true
		default:
			return first{}, false
		}
	})
	if got.waited {
		t.Fatalf("%s waited for the reconnect, with its caller's lock held", what)
	}
	return got.err
}

// A stored publish made under a lock (WithLockHeld) whose acknowledgement the loss of its
// connection took answers that loss without waiting for the reconnect: sendStored sends such a
// publish again once the connection is back (Reconnected) for a caller that holds nothing, and
// leaves the retry to a caller that holds a lock, which lets its lock go first. The hold withholds
// the stream's acknowledgement, then cuts the connection and refuses every reconnect
// (testnats.ReplyHold.Cut), so the publish's request ends at the drop and no reconnect comes while
// the row reads the answer. The row decides by order: the answer must come before any pass of the
// client's wait for a reconnect.
//
// The control is sendStored waiting in Reconnected whatever its caller holds: the publish begins
// that wait, and the row fails there.
func TestAMarkedStoredPublishWhoseAnswerTheLossTookAnswersAtOnce(t *testing.T) {
	t.Parallel()
	waits := newReconnectWaitWatch()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithStreamSubjectsRefresh(time.Hour), waits.option())
	if err != nil {
		t.Fatalf("connect the main client through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	subject := contracts.AgentSubject(contracts.NoProject, "ses_marked_resend")
	held := hold.Hold(subject)
	ctx, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		answered <- client.PublishStoredAs(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "marked-resend"}, "marked-resend")
	}()
	testwait.Until(t, "the hold to withhold the stream's acknowledgement of the publish", func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case err := <-answered:
			t.Fatalf("the publish answered %v before the hold withheld its acknowledgement", err)
		default:
		}
		return struct{}{}, false
	})
	waits.armed.Store(true)
	hold.Cut()
	err = answerBeforeAnyWait(t, "the publish made under a lock whose acknowledgement the loss took", answered, waits)
	if !errors.Is(err, ErrRequestLostWithConnection) || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("the publish made under a lock whose acknowledgement the loss took answered %v, want ErrRequestLostWithConnection wrapped in ErrUnacknowledged, a publish the stream may hold", err)
	}
}

// A core request (RequestCore, the connection probe a send makes) made under a lock (WithLockHeld)
// while the hub holds the handshake of its connection's reconnect answers ErrRequestLostWithConnection,
// unsent, while the handshake is still held: its wait for the connection (watchForSend,
// connForRequest) reads the connection's status within ConnLockWait, where nats.go's own Status
// waits for its connection lock, which the handshake holds. A caller that waited for the reconnect
// would hold its lock through the whole handshake. The row decides by events: the answer must come
// while the handshake is held, and before any pass of the client's wait for a reconnect.
//
// The control is watchForSend waiting through ensureConnWithContext whatever its caller holds: the
// request gives no answer while the handshake is held, and the row fails at the test's give-up.
func TestAMarkedCoreRequestDuringAHeldHandshakeAnswersAtOnce(t *testing.T) {
	t.Parallel()
	waits := newReconnectWaitWatch()
	client, hold := proxiedClient(t, WithStreamSubjectsRefresh(time.Hour), waits.option())
	awaitHeld(t, hold.Hold())
	ctx, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	waits.armed.Store(true)
	answered := make(chan error, 1)
	go func() {
		_, err := client.RequestCore(ctx, "envoy.marked.request", nats.NewInbox(), nats.Header{ConnectionProbeHeader: []string{"1"}})
		answered <- err
	}()
	err := answerBeforeAnyWait(t, "the core request made under a lock during the held handshake", answered, waits)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
		t.Fatalf("the core request made under a lock during the held handshake answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent", err, RequestUnsent(err))
	}
	select {
	case <-hold.Ended():
		t.Fatal("the core request made under a lock answered only once the held handshake had ended")
	default:
	}
}
