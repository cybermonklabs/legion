package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldCallWindow = 15 * time.Second

func answeringSubject(t *testing.T, what string) (subject string, responder *nats.Conn, counted *nats.Subscription) {
	t.Helper()
	responder = testnats.Connect(t, testnats.URL(t))
	subject = fmt.Sprintf("lock-held.%s.%d", what, time.Now().UnixNano())
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) { _ = msg.Respond([]byte("answer")) }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	counted, err := responder.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the counter: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	return subject, responder, counted
}

func requestsReached(t *testing.T, conn, responder *nats.Conn, counted *nats.Subscription) int {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the client's connection: %v", err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder: %v", err)
	}
	reached, _, err := counted.Pending()
	if err != nil {
		t.Fatalf("count the requests that reached the subject: %v", err)
	}
	return reached
}

type heldCall struct {
	answer <-chan error
	id     uint64
}

func startHeldCall(call func() error) heldCall {
	answer, started := make(chan error, 1), make(chan uint64, 1)
	go func() {
		started <- goroutinetest.ID()
		answer <- call()
	}()
	return heldCall{answer: answer, id: <-started}
}

func stopBeforeRead(t *testing.T, set func(func()), call func() error) (heldCall, func()) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(proceed)
	set(sync.OnceFunc(func() {
		close(reached)
		<-resume
	}))
	started := startHeldCall(call)
	select {
	case <-reached:
		return started, proceed
	case err := <-started.answer:
		t.Fatalf("the request answered %v before reaching the read", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the request never reached the read")
	}
	return heldCall{}, nil
}

func heldReconnectRead(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, set func(func()), call func() error) (func(), heldCall) {
	t.Helper()
	started, proceed := stopBeforeRead(t, set, call)
	release := hold.HoldWriteLockUnfrozen(t, conn)
	life := followed(conn)
	if life == nil || !life.reportsUp() {
		t.Fatal("the client has no live status before the reconnect report")
	}
	life.states <- nats.RECONNECTING
	if life.reportsUp() {
		t.Fatal("the status record missed the reconnect report")
	}
	proceed()
	return func() {
		life.states <- nats.CONNECTED
		release()
	}, started
}

func answeredWhileHeld(t *testing.T, conn *nats.Conn, what string, call heldCall) error {
	t.Helper()
	var (
		err    error
		parked bool
	)
	testwait.Until(t, what+" to answer while nats.go's connection lock is held", func() (string, bool) {
		select {
		case err = <-call.answer:
			return "answered", true
		default:
		}
		if parkedOnConnLock(call.id) {
			parked = true
			return "parked taking nats.go's connection lock", true
		}
		return "no answer yet", false
	})
	if parked {
		t.Fatalf("%s waits for nats.go's connection lock on its caller's goroutine, with no bound but nats.go's", what)
	}
	testnats.RequireLockHeld(t, conn)
	return err
}

func parkedOnConnLock(id uint64) bool {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if !strings.HasPrefix(trace, header) {
			continue
		}
		state, _, _ := strings.Cut(trace, "\n")
		return strings.Contains(state, "[sync.") && strings.Contains(trace, "sync.(*RWMutex).") && strings.Contains(trace, natsFrame)
	}
	return false
}

const natsFrame = "github.com/nats-io/nats%2ego."

func TestALockHeldSizeCheckGivesItsLimitReadConnLockWait(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	if client.ConnectedConn() != conn {
		t.Fatal("UNKNOWN: the client reads no connected connection, or another than its own")
	}
	maxPayload := conn.MaxPayload()
	if cached := client.maxPayload.Load(); cached != maxPayload {
		t.Fatalf("UNKNOWN: the cached limit is %d, want the server's, %d", cached, maxPayload)
	}
	item := contracts.Envelope{
		EventID:        "event",
		Source:         "agent",
		SourceEventID:  "source-event",
		Topic:          "notifications.team.lock-held-too-large",
		DedupeKey:      "publish.lock-held-too-large",
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "a message past the max payload",
		Payload:        strings.Repeat("p", int(maxPayload)),
		TraceID:        "trace",
	}
	release := hold.HoldWriteLockUnfrozen(t, conn)
	call := startHeldCall(func() error { return client.TooLargeToPublish(item) })
	err := answeredWhileHeld(t, conn, "the size check while a write holds the lock", call)
	release()
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("size check while the lock was held = %v, want ErrTooLarge from the cached limit", err)
	}
	if err := client.TooLargeToPublish(item); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("control: size check after release = %v, want ErrTooLarge", err)
	}
}

func TestALockHeldCallMadeWhileItsConnectionIsDownAnswersTheLossAtOnce(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	unowned := testnats.Connect(t, hold.URL(), func(o *nats.Options) error {
		o.AllowReconnect = true
		o.MaxReconnect = -1
		o.ReconnectWait = 50 * time.Millisecond
		o.ReconnectBufSize = -1
		return nil
	})
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_lock_held_down_%d", time.Now().UnixNano()))
	var bucketCalls atomic.Int64
	calls := map[string]func(ctx context.Context) error{
		"StartRequestStoredWithin": func(ctx context.Context) error {
			_, err := client.StartRequestStoredWithin(ctx, stored, contracts.Envelope{EventID: "evt-lock-held-down", Topic: stored}, "lock-held-down", Keep{})
			return err
		},
		"HandoverSuccessors": func(ctx context.Context) error {
			_, err := client.HandoverSuccessors(ctx, "ses_lock_held_down")
			return err
		},
		"UpdateExistingConsumer": func(ctx context.Context) error {
			_, err := client.UpdateExistingConsumer(ctx, Stream, nats.ConsumerConfig{Durable: "lock-held-down"})
			return err
		},
		"Bounded": func(ctx context.Context) error {
			_, _, err := Bounded(ctx, unowned, func() (struct{}, error) {
				bucketCalls.Add(1)
				return struct{}{}, nil
			})
			return err
		},
		"RequestConfirmedMsgOnConn": func(ctx context.Context) error {
			_, err := RequestConfirmedMsgOnConn(ctx, unowned, &nats.Msg{Subject: stored, Data: []byte("{}")})
			return err
		},
	}
	names := []string{"StartRequestStoredWithin", "HandoverSuccessors", "UpdateExistingConsumer", "Bounded", "RequestConfirmedMsgOnConn"}

	for _, c := range []*nats.Conn{conn, unowned} {
		reconnecting := c.StatusChanged(nats.RECONNECTING)
		defer c.RemoveStatusListener(reconnecting)
		if c == conn {
			hold.Cut()
			t.Cleanup(hold.Restore)
		}
		if c.Status() != nats.RECONNECTING {
			testwait.Receive(t, "each connection to report RECONNECTING once the proxy cut it", reconnecting)
		}
	}

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
			defer cancel()
			before := bucketCalls.Load()
			err := testnats.Answers(t, name+" made under a held lock while its connection is down", func() error {
				return calls[name](WithLockHeld(ctx))
			})[0]
			if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) {
				t.Errorf("%s made under a held lock while its connection was down answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent", name, err, RequestUnsent(err))
			}
			if n := bucketCalls.Load() - before; n != 0 {
				t.Errorf("%s made under a held lock while its connection was down called its call %d time(s), want none", name, n)
			}
			unheldCtx, cancelUnheld := context.WithTimeout(context.Background(), heldBound)
			defer cancelUnheld()
			unheld := testnats.Answers(t, name+" made with no lock held while its connection is down", func() error {
				return calls[name](unheldCtx)
			})[0]
			if !errors.Is(unheld, ErrReconnecting) || !errors.Is(unheld, context.DeadlineExceeded) || errors.Is(unheld, ErrRequestLostWithConnection) {
				t.Errorf("control: %s made with no lock held while its connection was down answered %v, want its ctx's end while it waited for the connection", name, unheld)
			}
		})
	}
	hold.Restore()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the client's connection to reconnect once the proxy was restored", conn.IsConnected)
}

func TestALockHeldCallOnAClosedUnownedConnectionAnswersNatsClose(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the handle's client: %v", err)
	}
	conn := client.Connection()
	streams, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the jetstream context: %v", err)
	}
	kv := NewKeyValue(namedBucket{name: "lock-held-closed"}, nil, streams)
	closeClient(t, client)
	if clientOwning(conn) != nil {
		t.Fatal("control: a closed client still owns its connection, so this row does not read the no-owner wait")
	}

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	var calls int
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (struct{}, error) {
		calls++
		return struct{}{}, conn.Flush()
	})
	if calls != 1 {
		t.Fatalf("the call ran %d times, want once: a closed connection has no reconnect to wait for", calls)
	}
	if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the call on the closed connection answered %v (answered %t), want nats.go's close answer, not the loss", err, answeredCall)
	}
}

func TestALockHeldCallOnAReplacedConnectionAnswersItsClientsLoss(t *testing.T) {
	t.Parallel()
	relay := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv := lostReplyBucket(t, client)
	replaced := client.Connection()
	replaced.Close()
	testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the client to replace its closed connection",
		func() bool { return client.Connected() && client.Connection() != replaced })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	_, answeredCall, err := BoundedOn(WithLockHeld(ctx), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := BoundedOn(WithLockHeld(ctx), fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
}
