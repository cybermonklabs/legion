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

const heldCallTries = 3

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

type lockTake struct {
	release func()
	err     error
}

func takeLockOnce(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, taken chan<- lockTake) func() {
	var (
		once    sync.Once
		mu      sync.Mutex
		ended   bool
		release func()
	)
	t.Cleanup(func() {
		mu.Lock()
		ended = true
		letGo := release
		mu.Unlock()
		if letGo != nil {
			letGo()
		}
	})
	return func() {
		once.Do(func() {
			letGo, err := hold.TakeWriteLock(conn)
			mu.Lock()
			over := ended
			if !over {
				release = letGo
			}
			mu.Unlock()
			if over {
				if letGo != nil {
					letGo()
				}
				err = errors.New("the row had ended before its seam took nats.go's connection lock")
			}
			taken <- lockTake{release: letGo, err: err}
		})
	}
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

func reachSeam[T any](t *testing.T, arm func() <-chan T, call func() error) (T, heldCall) {
	t.Helper()
	for try := 1; ; try++ {
		reached := arm()
		started := startHeldCall(call)
		select {
		case report := <-reached:
			return report, started
		case err := <-started.answer:
			select {
			case report := <-reached:
				kept := make(chan error, 1)
				kept <- err
				return report, heldCall{answer: kept, id: started.id}
			default:
			}
			if try < heldCallTries && errors.Is(err, ErrRequestLostWithConnection) && RequestUnsent(err) {
				t.Logf("try %d answered %v without running its seam: a read before the seam ran out its bound of ConnLockWait on a free lock; making the call again", try, err)
				continue
			}
			t.Fatalf("control: the call answered %v without running its seam", err)
		case <-testwait.Context(t).Done():
			t.Fatal("control: gave up waiting for the call to reach its seam")
		}
	}
}

func heldTake(t *testing.T, hold *testnats.HandshakeHold, conn *nats.Conn, set func(seam func()), call func() error) (lockTake, heldCall) {
	t.Helper()
	take, started := reachSeam(t, func() <-chan lockTake {
		taken := make(chan lockTake, 1)
		set(takeLockOnce(t, hold, conn, taken))
		return taken
	}, call)
	if take.err != nil {
		t.Fatalf("the seam could not take nats.go's connection lock: %v", take.err)
	}
	t.Cleanup(take.release)
	return take, started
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

func TestALockHeldRequestWithoutAdmissionAnswersTheLossWhenItsReadsWaitForNatsLock(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	var calls atomic.Int64
	requestOn := func(on *Client) func(ctx context.Context) (*nats.StreamInfo, error) {
		return func(ctx context.Context) (*nats.StreamInfo, error) {
			calls.Add(1)
			return on.JS().StreamInfo(Stream, nats.Context(ctx))
		}
	}
	request := requestOn(client)

	t.Run("watch_read", func(t *testing.T) {
		lossClient, lossHold := heldHandshakeClient(t, withLossAtOnce(), WithStreamSubjectsRefresh(time.Hour))
		for _, form := range []struct {
			name   string
			client *Client
			hold   *testnats.HandshakeHold
			mark   func(context.Context) context.Context
		}{
			{name: "marked", client: client, hold: hold, mark: WithLockHeld},
			{name: "loss_at_once_client", client: lossClient, hold: lossHold, mark: func(ctx context.Context) context.Context { return ctx }},
		} {
			t.Run(form.name, func(t *testing.T) {
				calls.Store(0)
				held := form.client.Connection()
				release := form.hold.HoldWriteLockUnfrozen(t, held)
				ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
				defer cancel()
				call := startHeldCall(func() error {
					_, err := RequestOnConnectionWithoutWait(form.mark(ctx), form.client, requestOn(form.client))
					return err
				})
				err := answeredWhileHeld(t, held, "a request without admission whose watch waits for nats.go's lock", call)
				if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 || ctx.Err() != nil {
					t.Errorf("the request answered %v (unsent: %t, ctx: %v) after %d request(s), want ErrRequestLostWithConnection, unsent, while ctx runs, and none", err, RequestUnsent(err), ctx.Err(), calls.Load())
				}
				release()
			})
		}
	})
	t.Run("status_read", func(t *testing.T) {
		calls.Store(0)
		ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
		defer cancel()
		take, call := heldTake(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})
		err := answeredWhileHeld(t, conn, "a request without admission whose status read waits for nats.go's lock", call)
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 || ctx.Err() != nil {
			t.Errorf("the request answered %v (unsent: %t, ctx: %v) after %d request(s), want ErrRequestLostWithConnection, unsent, while ctx runs, and none", err, RequestUnsent(err), ctx.Err(), calls.Load())
		}
		take.release()
	})
	t.Run("no_lock_held_control", func(t *testing.T) {
		calls.Store(0)
		release := hold.HoldWriteLockUnfrozen(t, conn)
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		err := testnats.Answers(t, "a request without admission made with no lock held", func() error {
			_, err := RequestOnConnectionWithoutWait(ctx, client, request)
			return err
		})[0]
		if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection) {
			t.Errorf("control: the request made with no lock held answered %v, want its ctx's end while it waited for the lock", err)
		}
		release()
	})
	t.Run("connection_down", func(t *testing.T) {
		calls.Store(0)
		reconnecting := conn.StatusChanged(nats.RECONNECTING)
		hold.Cut()
		t.Cleanup(hold.Restore)
		if conn.Status() != nats.RECONNECTING {
			testwait.Receive(t, "the connection to report RECONNECTING", reconnecting)
		}
		conn.RemoveStatusListener(reconnecting)
		ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
		defer cancel()
		err := testnats.Answers(t, "a request without admission made under a held lock while its connection is down", func() error {
			_, err := RequestOnConnectionWithoutWait(WithLockHeld(ctx), client, request)
			return err
		})[0]
		if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || calls.Load() != 0 {
			t.Errorf("the request made while its connection was down answered %v (unsent: %t) after %d request(s), want ErrRequestLostWithConnection, unsent, and none", err, RequestUnsent(err), calls.Load())
		}
		hold.Restore()
		testwait.WithinPolling(t, 30*time.Second, 10*time.Millisecond, "the connection to reconnect once the proxy was restored", conn.IsConnected)
	})
}

func TestALockHeldRequestOnAnUnownedConnectionAnswersTheLossWhenItsWatchWaitsForNatsLock(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	unowned := testnats.Connect(t, hold.URL())
	subject, responder, counted := answeringSubject(t, "unowned-watch")
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, unowned, func(seam func()) {
		begins := func(conn *nats.Conn) {
			if conn == unowned {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := RequestConfirmedMsgOnConn(WithLockHeld(ctx), unowned, &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	err := answeredWhileHeld(t, unowned, "a request on a connection no client owns whose watch waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request on a connection no client owns answered %v (unsent: %t, ctx: %v) while nats.go's lock held its watch, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
	if reached := requestsReached(t, unowned, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestALockHeldRequestNamesItsErrorWithinConnLockWaitWhileNatsLockIsHeld(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		options []ConnectOption
		mark    func(context.Context) context.Context
	}{
		{name: "marked", mark: WithLockHeld},
		{name: "loss_at_once_client", options: []ConnectOption{withLossAtOnce()}, mark: func(ctx context.Context) context.Context { return ctx }},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t, append([]ConnectOption{WithStreamSubjectsRefresh(time.Hour)}, form.options...)...)
			conn := client.Connection()
			t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
			ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
			defer cancel()
			take, call := heldTake(t, hold, conn, func(seam func()) { client.replyWaitBegins.Store(&seam) }, func() error {
				_, err := client.requestConfirmed(form.mark(ctx), fmt.Sprintf("lock-held.no-responders.%d", time.Now().UnixNano()), []byte("{}"))
				return err
			})
			err := answeredWhileHeld(t, conn, "a request whose error is named while nats.go's lock is held", call)
			if !errors.Is(err, nats.ErrNoResponders) || !errors.Is(err, ErrReconnecting) || ctx.Err() != nil {
				t.Errorf("the request answered %v (ctx: %v) while nats.go's lock held the read that names its error, want nats.ErrNoResponders named as made while nats.go reconnects, while ctx runs", err, ctx.Err())
			}
			take.release()
		})
	}
}

func TestALockHeldConsumerUpdateAnswersTheLossWhenItsVersionReadWaitsForNatsLock(t *testing.T) {
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	t.Cleanup(func() { heldStateReadBegins.Store(nil) })

	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, conn, func(seam func()) {
		begins := func(read *nats.Conn) {
			if read == conn {
				seam()
			}
		}
		heldStateReadBegins.Store(&begins)
	}, func() error {
		_, err := client.UpdateExistingConsumer(WithLockHeld(ctx), Stream, nats.ConsumerConfig{Durable: "lock-held-version-read"})
		return err
	})
	err := answeredWhileHeld(t, conn, "a consumer update whose version read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the consumer update answered %v (unsent: %t, ctx: %v) while nats.go's lock held its read of the server's version, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
}

func TestALockHeldRequestWhoseConnectionDroppedBeforeItsSendAnswersTheLoss(t *testing.T) {
	t.Parallel()
	type pause struct {
		at, goOn chan struct{}
		release  func()
	}
	var armed atomic.Pointer[pause]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if p := armed.Swap(nil); p != nil {
			close(p.at)
			<-p.goOn
		}
	}))
	conn := client.Connection()
	stored := contracts.LegacyAgentSubject(fmt.Sprintf("ses_lock_held_dropped_%d", time.Now().UnixNano()))
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	var current *pause
	_, call := reachSeam(t, func() <-chan struct{} {
		p := &pause{at: make(chan struct{}), goOn: make(chan struct{})}
		p.release = sync.OnceFunc(func() { close(p.goOn) })
		t.Cleanup(p.release)
		current = p
		armed.Store(p)
		return p.at
	}, func() error {
		_, err := client.LastStoredMessage(WithLockHeld(ctx), stored)
		return err
	})
	life := lifeOf(conn).current()
	hold.HoldReconnectUntilEnded(t, conn)
	testwait.Receive(t, "the connection's life to end at the drop", life)
	current.release()
	err := answeredWhileHeld(t, conn, "the read whose connection dropped before its send, while a handshake holds nats.go's lock,", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the read whose connection dropped before its send answered %v (unsent: %t, ctx: %v), want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	releaseUntilConnected(t, hold, conn)
}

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

func lockHeldBoundedOn[T any](t *testing.T, ctx context.Context, kv KeyValue, call func() (T, error)) (T, bool, error) {
	t.Helper()
	for try := 1; ; try++ {
		value, answered, err := BoundedOn(WithLockHeld(ctx), kv, call)
		if try < heldCallTries && !answered && errors.Is(err, ErrRequestLostWithConnection) && !Reconnected(ctx, err) {
			t.Logf("try %d answered %v, a loss naming no client, without its call: the wait's read ran out its bound of ConnLockWait on a free lock; making the call again", try, err)
			continue
		}
		return value, answered, err
	}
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
	_, answeredCall, err := lockHeldBoundedOn(t, ctx, kv, func() (struct{}, error) {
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
	_, answeredCall, err := lockHeldBoundedOn(t, ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if answeredCall || !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a marked call on the handle of the replaced connection answered %v (answered %t), want the loss, unsent, and not nats.ErrConnectionClosed", err, answeredCall)
	}
	if !Reconnected(ctx, err) {
		t.Fatalf("Reconnected did not match %v, so the loss names no client and its caller reads it as lasting", err)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := lockHeldBoundedOn(t, ctx, fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a marked call on a handle of the client's connection answered %v, want the bucket's own answer", err)
	}
}

func TestALockHeldRequestGivesItsReadBeforeThePublishConnLockWait(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "before-publish")
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, conn, func(seam func()) {
		begins := func(context.Context) { seam() }
		client.beforeConfirmedPublish.Store(&begins)
	}, func() error {
		_, err := client.requestConfirmed(WithLockHeld(ctx), subject, []byte("{}"))
		return err
	})
	err := answeredWhileHeld(t, conn, "a request whose read before its publish waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || ctx.Err() != nil {
		t.Errorf("the request answered %v (unsent: %t, ctx: %v) while nats.go's lock held its read before the publish, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}

func TestALockHeldGatedRequestGivesItsMarkerReadConnLockWait(t *testing.T) {
	t.Parallel()
	var beforeSend atomic.Pointer[func()]
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour), withBeforeRequestSend(func() {
		if hook := beforeSend.Swap(nil); hook != nil {
			(*hook)()
		}
	}))
	conn := client.Connection()
	subject, responder, counted := answeringSubject(t, "gated")
	gate := &markerGate{}
	gate.openFor(conn, conn.Stats().Reconnects)
	client.marker.Store(gate)
	if err := client.MarkerUnread(); err != nil {
		t.Fatalf("control: the marker gate is shut (%v), so the gated request would read nothing of nats.go's for it", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldCallWindow)
	defer cancel()
	take, call := heldTake(t, hold, conn, func(seam func()) { beforeSend.Store(&seam) }, func() error {
		_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: subject, Data: []byte("{}")})
		return err
	})
	err := answeredWhileHeld(t, conn, "a gated request whose marker read waits for nats.go's lock", call)
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrMarkerUnread) || ctx.Err() != nil {
		t.Errorf("the gated request answered %v (unsent: %t, ctx: %v) while nats.go's lock held its marker read, want ErrRequestLostWithConnection, unsent, while ctx runs", err, RequestUnsent(err), ctx.Err())
	}
	take.release()
	if reached := requestsReached(t, conn, responder, counted); reached != 0 {
		t.Errorf("the gated request answered unsent and %d request(s) reached the responder's subject", reached)
	}
}
