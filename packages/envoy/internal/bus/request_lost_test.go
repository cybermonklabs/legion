package bus

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitFlushedSinceDrop(t *testing.T, relay *testnats.UnansweredRelay) {
	t.Helper()
	testwait.Until(t, "the server to answer the flush behind the dropped "+relay.Subject(), func() (bool, bool) {
		flushed := relay.FlushedSinceDrop()
		return flushed, flushed
	})
}

func TestAConsumerCallLostWithItsConnectionFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	const session = "ses_call_lost_with_connection"
	name, ok := SessionConsumerName(session)
	if !ok {
		t.Fatalf("no consumer name for %s", session)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", name))
	consumers, err := ConnectSessionConsumers([]string{relay.URL()}, 0, nil)
	if err != nil {
		t.Fatalf("connect session consumers through the relay: %v", err)
	}
	t.Cleanup(consumers.Close)
	conn := consumers.client.Connection()

	relay.Arm(3)
	answers := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		_, err := consumers.Info(ctx, session)
		return err
	}, nil)
	testnats.AwaitSent(t, relay, 1, "a consumer info", answers)
	awaitFlushedSinceDrop(t, relay)
	relay.RequireLostAtTheDrop(t, "a consumer info", conn, answers, ErrRequestLostWithConnection)
}

func lostRelayedJetStream(t *testing.T, relay *testnats.UnansweredRelay, options ...ConnectOption) (*Client, nats.JetStreamContext) {
	t.Helper()
	client, err := Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the client whose connection the read goes out on: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := client.Conn.JetStream(nats.MaxWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open JetStream through the relay: %v", err)
	}
	return client, js
}

func requireCallbacksPastAHeldLine(t *testing.T, relay *testnats.UnansweredRelay, client *Client) {
	t.Helper()
	relay.Cut()
	testwait.Until(t, "the client's disconnect callback to mark it down while its held line is not yet written", func() (bool, bool) {
		up := client.Connected()
		return up, !up
	})
	relay.Restore()
	testwait.Until(t, "the client's reconnect callback to mark it up again while its held line is not yet written", func() (bool, bool) {
		up := client.Connected()
		return up, up
	})
}

type heldReconnectLine struct {
	entered chan struct{}
	enter   sync.Once
	release chan struct{}
}

func (h *heldReconnectLine) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldReconnectLine) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "envoy nats reconnected" {
		return nil
	}
	h.enter.Do(func() { close(h.entered) })
	<-h.release
	return nil
}

func (h *heldReconnectLine) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *heldReconnectLine) WithGroup(string) slog.Handler { return h }

func TestALostRequestFailsAtTheDropWhileTheReconnectLineIsHeld(t *testing.T) {
	t.Parallel()
	const (
		bucket = "envoy_read_lost_under_held_line"
		key    = "ses_read_lost_under_held_line"
	)
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+"."+key)
	h := &heldReconnectLine{entered: make(chan struct{}), release: make(chan struct{})}
	client, js := lostRelayedJetStream(t, relay, WithLogger(slog.New(h)))
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	t.Cleanup(func() { close(h.release) })
	kv, err := EnsureKeyValue(t.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	relay.RequireLost(t, client.Conn, "a KV read whose reconnect line is held", ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		return err
	})

	testwait.Receive(t, "the client to write its envoy nats reconnected line after the read's failure", h.entered)
	requireCallbacksPastAHeldLine(t, relay, client)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its read must answer within the held handshake's attempt, a wall-clock bound.
func TestAReadThroughBoundedOnWaitsForNoOtherClientsHeldHandshake(t *testing.T) {
	const (
		bucket = "envoy_read_beside_held_handshake"
		key    = "ses_read_beside"
	)
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	kv, err := EnsureKeyValue(t.Context(), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put(key, []byte("row")); err != nil {
		t.Fatalf("write the key the row reads: %v", err)
	}

	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	lane, err := Connect([]string{hold.URL()})
	if err != nil {
		t.Fatalf("connect the other client through the handshake hold: %v", err)
	}
	t.Cleanup(lane.Close)
	t.Cleanup(hold.Release)
	laneConn := lane.Connection()
	hold.HoldReconnect(t, laneConn)
	resent := make(chan struct{})
	go func() {
		_ = lane.ResendRefusedCore()
		close(resent)
	}()
	const heldFor = 50 * time.Millisecond
	var takenSince time.Time
	testwait.Until(t, fmt.Sprintf("the other client's ResendRefusedCore to hold its lock during its held handshake (taken at every look for %s)", heldFor), func() (time.Duration, bool) {
		select {
		case <-resent:
			t.Fatal("the other client's ResendRefusedCore returned during its held handshake: it did not hold its lock")
		default:
		}
		if lane.mu.TryLock() {
			lane.mu.Unlock()
			takenSince = time.Time{}
			return 0, false
		}
		if takenSince.IsZero() {
			takenSince = time.Now()
		}
		held := time.Since(takenSince)
		return held, held >= heldFor
	})

	answers := hold.AnswersWithinAttempt(t, laneConn, "a read through BoundedOn beside another client's held handshake", func() error {
		entry, answered, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get(key) })
		if err == nil && (!answered || string(entry.Value()) != "row") {
			return errors.New("the read answered no row")
		}
		return err
	})
	if answers[0] != nil {
		t.Fatalf("a read through BoundedOn beside another client's held handshake: %v", answers[0])
	}
}

func streamInfoThroughRelay(t *testing.T) (*testnats.UnansweredRelay, *Client) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	client, err := Connect([]string{relay.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client
}

func TestATakeoverRecordsReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	relay, client := streamInfoThroughRelay(t)
	relay.RequireLost(t, client.Connection(), "a read of the takeover records", ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := client.TakeoverRecords(ctx, "")
		return err
	})

	ctx := testwait.Context(t)
	if _, err := client.TakeoverRecords(ctx, ""); err != nil {
		t.Fatalf("the read of the takeover records again after the reconnect = %v, want an answer", err)
	}
}

func TestAKeepTimeLanesReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	relay, client := streamInfoThroughRelay(t)
	role := fmt.Sprintf("lost-keep-time-lanes-%d", time.Now().UnixNano())
	relay.RequireLost(t, client.Connection(), "a read of a role's keep-time lanes", ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := client.KeptRoleForLaneSubjects(ctx, role)
		return err
	})

	ctx := testwait.Context(t)
	if _, err := client.KeptRoleForLaneSubjects(ctx, role); err != nil {
		t.Fatalf("the read of the keep-time lanes again after the reconnect = %v, want an answer", err)
	}
}

func TestAKeptCopyReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	subject := KeptRoleSubject(fmt.Sprintf("lost-kept-copy-read-%d", time.Now().UnixNano()))
	stored, err := owner.JS().Publish(subject, []byte(`{"copy":1}`))
	if err != nil {
		t.Fatalf("store a kept copy on %s: %v", subject, err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, storedMessageAPI)
	client, err := Connect([]string{relay.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	waiting := make(chan struct{}, 1)
	replyWait := func() {
		if relay.Sent() == 1 {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	relay.Arm(1)
	answers := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		_, err := client.LastStoredMessage(ctx, subject)
		return err
	}, nil)
	testwait.UntilBeforeAnswer(t, "the read to enter its connection-watched wait for the reply",
		"a read of a kept lane", answers, func() (bool, bool) {
			select {
			case <-waiting:
				return true, true
			default:
				return false, false
			}
		})
	relay.RequireLostAtTheDrop(t, "a read of a kept lane", conn, answers, ErrRequestLostWithConnection)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the lost read sent %d requests, want one: a request that may have reached the server is not sent again", sent)
	}

	ctx := testwait.Context(t)
	read, err := client.NextStoredMessage(ctx, subject, stored.Sequence)
	if err != nil {
		t.Fatalf("the read of the kept copy again after the reconnect = %v, want an answer", err)
	}
	if read.Sequence != stored.Sequence {
		t.Fatalf("the read of the kept copy again after the reconnect answered sequence %d, want %d, the copy stored on %s", read.Sequence, stored.Sequence, subject)
	}
}

func TestARequestWithoutAdmissionReturnsItsReconnectRefusalWithoutWaitingOrSending(t *testing.T) {
	t.Parallel()
	const durable = "without-admission"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", durable))
	proxy := testnats.StartProxy(t, relay.URL())
	client, err := Connect([]string{proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the read's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	relay.Arm(0)
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	proxy.Cut()
	if conn.Status() != nats.RECONNECTING {
		testwait.Receive(t, "the read's connection to report RECONNECTING", reconnecting)
	}
	conn.RemoveStatusListener(reconnecting)

	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	waited := client.reconnectWaits.Load()
	var calls atomic.Int64
	var native error
	returned := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		proxy.Restore()
		testwait.Receive(t, "the no-admission read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			calls.Add(1)
			info, err := client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
			native = err
			return info, err
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to refuse while its connection is still down", returned)
	if !errors.Is(err, ErrReconnecting) || err != native || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the no-admission read answered %v, native %v; want the unchanged reconnect refusal, not an in-flight loss", err, native)
	}
	if ctx.Err() != nil || conn.Status() != nats.RECONNECTING {
		t.Fatalf("control: the caller ended (%v) or the connection returned (%s) before the read refused", ctx.Err(), conn.Status())
	}
	if got := client.reconnectWaits.Load(); got != waited {
		t.Fatalf("the no-admission read entered the reconnect wait: count %d, was %d", got, waited)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("the no-admission read invoked its request %d times, want one native refusal", got)
	}
	if got := relay.Sent(); got != 0 {
		t.Fatalf("the disconnected no-admission read sent %d requests, want none", got)
	}
}

func TestARequestWithoutAdmissionKeepsItsWatchAcrossAReconnectBeforeSend(t *testing.T) {
	t.Parallel()
	const durable = "without-admission-watch"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", durable))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var hookConn atomic.Pointer[nats.Conn]
	var cut sync.Once
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour),
		withBeforeRequestSend(func() {
			conn := hookConn.Load()
			if conn == nil {
				return
			}
			cut.Do(func() {
				connected := conn.StatusChanged(nats.CONNECTED)
				defer conn.RemoveStatusListener(connected)
				relay.Drop()
				select {
				case <-connected:
				case <-ctx.Done():
				}
			})
		}))...)
	if err != nil {
		t.Fatalf("connect the watched read's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	before := conn.Stats().Reconnects
	hookConn.Store(conn)
	relay.Arm(1)
	returned := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the watched no-admission read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			return client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to report the reconnect completed inside its pre-send hook", returned)
	if !errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the no-admission read answered %v after its pre-send reconnect, want the watched in-flight loss", err)
	}
	if ctx.Err() != nil || conn.Stats().Reconnects == before {
		t.Fatalf("control: the caller ended (%v) or the pre-send reconnect never completed", ctx.Err())
	}
}

type heldFlushClock struct {
	clock.Clock
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *heldFlushClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	child, cancel := c.Clock.WithTimeout(ctx, d)
	if !c.armed.CompareAndSwap(true, false) {
		return child, cancel
	}
	return child, func() {
		close(c.entered)
		<-c.release
		cancel()
	}
}

func (c *heldFlushClock) unblock() {
	c.once.Do(func() { close(c.release) })
}

type heldFlushLink struct {
	client net.Conn
	server net.Conn
}

type heldFlushRelay struct {
	url      string
	subject  string
	armed    atomic.Bool
	forward  atomic.Bool
	refuse   atomic.Bool
	sends    atomic.Int64
	pending  chan heldFlushLink
	replied  chan uint64
	stop     chan struct{}
	stopOnce sync.Once

	mu        sync.Mutex
	reply     string
	replyOnce sync.Once
}

func startHeldFlushRelay(t *testing.T, target, subject string) *heldFlushRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("parse NATS URL %q: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for held flush relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &heldFlushRelay{
		url:     relayed.String(),
		subject: subject,
		pending: make(chan heldFlushLink, 1),
		replied: make(chan uint64, 1),
		stop:    make(chan struct{}),
	}
	t.Cleanup(func() {
		r.stopOnce.Do(func() { close(r.stop) })
		_ = listener.Close()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if r.refuse.Load() {
				_ = client.Close()
				continue
			}
			upstream, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go r.relay(client, upstream)
		}
	}()
	return r
}

func (r *heldFlushRelay) relay(client, server net.Conn) {
	defer client.Close()
	defer server.Close()
	go func() {
		r.down(client, server)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	dropped := false
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "PUB", "HPUB")
		if err != nil {
			return
		}
		isPub := len(fields) >= 3 && (strings.EqualFold(fields[0], "PUB") || strings.EqualFold(fields[0], "HPUB"))
		if isPub && r.armed.Load() && fields[1] == r.subject {
			if r.sends.Add(1) == 1 {
				dropped = true
				if !r.forward.Load() {
					continue
				}
				r.noteReply(fields)
			}
		}
		if dropped && len(fields) == 1 && strings.EqualFold(fields[0], "PING") {
			select {
			case r.pending <- heldFlushLink{client: client, server: server}:
			case <-r.stop:
				return
			}
			<-r.stop
			return
		}
		if _, err := server.Write(append(line, payload...)); err != nil {
			return
		}
	}
}

func (r *heldFlushRelay) noteReply(fields []string) {
	if (strings.EqualFold(fields[0], "PUB") && len(fields) == 4) || (strings.EqualFold(fields[0], "HPUB") && len(fields) == 5) {
		r.mu.Lock()
		r.reply = fields[2]
		r.mu.Unlock()
	}
}

func (r *heldFlushRelay) down(client, server net.Conn) {
	reader := bufio.NewReader(server)
	var msgs uint64
	for {
		line, payload, fields, err := testnats.ReadMessage(reader, "MSG", "HMSG")
		if err != nil {
			return
		}
		if _, err := client.Write(append(line, payload...)); err != nil {
			return
		}
		isMsg := len(fields) >= 4 && (strings.EqualFold(fields[0], "MSG") || strings.EqualFold(fields[0], "HMSG"))
		if !isMsg {
			continue
		}
		msgs++
		r.mu.Lock()
		reply := r.reply
		r.mu.Unlock()
		if reply != "" && fields[1] == reply {
			r.replyOnce.Do(func() { r.replied <- msgs })
		}
	}
}

func TestAStoredReadNamesAnInterruptedFlush(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, false)
}

func TestACoreRequestNamesAnInterruptedFlush(t *testing.T) {
	t.Parallel()
	interruptedFlushCases(t, true)
}

type interruptedFlushRow struct {
	name   string
	reply  bool
	refuse bool
	close  bool
	cancel bool
}

func interruptedFlushCases(t *testing.T, core bool) {
	t.Helper()
	const replyData = "held-flush-answer"
	for _, row := range []interruptedFlushRow{
		{name: "reconnected"},
		{name: "queued reply, reconnected", reply: true},
		{name: "still reconnecting", refuse: true},
		{name: "queued reply, still reconnecting", reply: true, refuse: true},
		{name: "explicit close", close: true},
		{name: "context ended after the reconnect", cancel: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect stream owner: %v", err)
			}
			t.Cleanup(owner.Close)
			subject := storedMessageAPI
			if core {
				subject = "notifications.test.held-flush"
			}
			if row.reply {
				if core {
					_, err = owner.Connection().Subscribe(subject, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(replyData))
					})
					if err != nil {
						t.Fatalf("subscribe the core responder: %v", err)
					}
					if err := owner.Connection().FlushWithContext(testnats.Context(t)); err != nil {
						t.Fatalf("flush the core responder: %v", err)
					}
				} else if _, err := owner.JS().Publish(KeptRoleSubject("held-flush"), []byte(replyData)); err != nil {
					t.Fatalf("store the lane's reply: %v", err)
				}
			}
			relay := startHeldFlushRelay(t, uri, subject)
			gate := &heldFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			client, err := Connect([]string{relay.url}, WithWindowClock(gate), WithPromptReconnect(),
				WithStreamSubjectsRefresh(time.Hour), WithSilentCutDetection(), WithSilentCutPingInterval(time.Duration(1<<63-1)))
			if err != nil {
				t.Fatalf("connect through held flush relay: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			before := conn.Stats().Reconnects
			subscriptionsBefore := conn.NumSubscriptions()
			connected := conn.StatusChanged(nats.CONNECTED)
			defer conn.RemoveStatusListener(connected)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			relay.forward.Store(row.reply)
			relay.armed.Store(true)
			gate.armed.Store(true)
			type answer struct {
				data string
				err  error
			}
			answers := make(chan answer, 1)
			go func() {
				if core {
					msg, err := client.RequestCore(ctx, subject, conn.NewInbox(), nil)
					if err != nil {
						answers <- answer{err: err}
					} else {
						answers <- answer{data: string(msg.Data)}
					}
				} else {
					msg, err := client.LastStoredMessage(ctx, KeptRoleSubject("held-flush"))
					answers <- answer{data: string(msg.Data), err: err}
				}
			}()
			link := testwait.Receive(t, "the request's pending PING", relay.pending)
			if row.reply {
				if subscriptions := conn.NumSubscriptions(); subscriptions != subscriptionsBefore+1 {
					t.Fatalf("the request connection has %d subscriptions, want exactly one more than its initial %d", subscriptions, subscriptionsBefore)
				}
				replyAt := testwait.Receive(t, "the relay to write the request's reply to the client", relay.replied)
				testwait.Until(t, "the request connection to take the reply (the last read is the messages it took)", func() (uint64, bool) {
					in := conn.Stats().InMsgs
					return in, in >= replyAt
				})
				if reconnects := conn.Stats().Reconnects; reconnects != 0 {
					t.Fatalf("control: the connection reconnected %d times before it took the reply, so the relay's count of one link is not the connection's", reconnects)
				}
			}
			relay.refuse.Store(row.refuse)
			if row.close {
				conn.Close()
			} else {
				_ = link.client.Close()
				_ = link.server.Close()
			}
			testwait.Receive(t, "the interrupted flush to return", gate.entered)
			switch {
			case row.close:
			case row.refuse:
				if status := conn.Status(); status != nats.RECONNECTING {
					t.Fatalf("with every redial refused the connection is %v, want RECONNECTING", status)
				}
			default:
				testwait.Receive(t, "the same connection to reconnect", connected)
				if client.Connection() != conn || conn.Stats().Reconnects <= before {
					t.Fatal("the original connection did not reconnect in place")
				}
			}
			if row.cancel {
				cancel()
			}
			gate.unblock()
			got := testwait.Receive(t, "the request to return", answers)
			err = got.err
			switch {
			case row.reply:
				if err != nil || got.data != replyData {
					t.Fatalf("interrupted flush with a queued reply = %q, %v; want %q without error", got.data, err, replyData)
				}
			case row.cancel:
				if !errors.Is(err, context.Canceled) || !errors.Is(err, nats.ErrConnectionClosed) ||
					errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("interrupted flush whose caller ended = %v; want context.Canceled retaining nats.ErrConnectionClosed, with neither name", err)
				}
			default:
				if !errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) ||
					errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrReconnecting) {
					t.Fatalf("interrupted flush = %v; want ErrRequestLostWithConnection, sent, and not nats.ErrConnectionClosed, which a caller reads as lasting", err)
				}
			}
			if got := relay.sends.Load(); got != 1 {
				t.Fatalf("the request was sent %d times; want exactly one, since it may have been sent", got)
			}
		})
	}
}

type pausedFlushClock struct {
	clock.Clock
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *pausedFlushClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if c.armed.CompareAndSwap(true, false) {
		close(c.entered)
		<-c.release
	}
	return c.Clock.WithTimeout(ctx, d)
}

func (c *pausedFlushClock) unblock() {
	c.once.Do(func() { close(c.release) })
}

func TestAConfirmedRequestWhoseFlushFollowsTheDropAnswersTheLossAtTheDrop(t *testing.T) {
	t.Parallel()
	forms := confirmedRequestForms("ses_flush_after_drop")
	read := slices.IndexFunc(forms, func(form confirmedRequestForm) bool { return form.name == "stored read" })
	if read < 0 {
		t.Fatal(`confirmedRequestForms has no form named "stored read"`)
	}
	locked := forms[read]
	locked.name, locked.mark = "stored read under its caller's lock", WithLockHeld
	for _, form := range append(forms, locked) {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			gate := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			client, err := Connect([]string{hold.URL()}, WithWindowClock(gate), WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			held := hold.Hold(form.prefix)
			ctx := form.marked(testnats.Context(t))
			gate.armed.Store(true)
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's flush", gate.entered)
			testwait.Receive(t, "the hold's withholding of the server's answer to the request", held.Withheld())
			hold.Cut()
			t.Cleanup(hold.Restore)
			testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
				status := conn.Status()
				return status, status == nats.RECONNECTING
			})
			gate.unblock()
			got := testwait.Receive(t, "the request's answer", answers)
			if !errors.Is(got, ErrRequestLostWithConnection) || errors.Is(got, nats.ErrConnectionClosed) || RequestUnsent(got) || ctx.Err() != nil {
				t.Fatalf("a request whose flush followed the drop answered %v (the shared give-up came: %v), want ErrRequestLostWithConnection, sent, and not nats.ErrConnectionClosed, before the shared give-up", got, ctx.Err())
			}
		})
	}
}

func TestAConfirmedRequestWhoseAnswerIsInItsInboxAtTheDropAnswersIt(t *testing.T) {
	t.Parallel()
	for _, form := range confirmedRequestForms("ses_answer_in_inbox") {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			gate := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			client, err := Connect([]string{hold.URL()}, WithWindowClock(gate), WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(gate.unblock)
			conn := client.Connection()
			reconnects := conn.Stats().Reconnects
			answered := hold.WatchReply(form.prefix)
			ctx := testnats.Context(t)
			gate.armed.Store(true)
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's flush", gate.entered)
			testwait.Receive(t, "the hold to forward the server's answer to the request to the client", answered)
			flushConn(t, "the client's connection once the answer came", conn)
			hold.Cut()
			testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
				status := conn.Status()
				return status, status == nats.RECONNECTING
			})
			hold.Restore()
			testwait.Until(t, "the client to reconnect through the hold (the last read is its reconnect count)", func() (uint64, bool) {
				count := conn.Stats().Reconnects
				return count, count > reconnects && conn.IsConnected()
			})
			gate.unblock()
			got := testwait.Receive(t, "the request's answer", answers)
			if got != nil {
				t.Fatalf("a request whose answer was in its inbox when its connection dropped before its flush answered %v (the loss: %t, unsent: %t), want the server's answer", got, errors.Is(got, ErrRequestLostWithConnection), RequestUnsent(got))
			}
		})
	}
}

type tryEndsClock struct{ clock.Clock }

func (tryEndsClock) WithTimeout(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	ended, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
	return &endsOnceRead{Context: ended}, cancel
}

type endsOnceRead struct {
	context.Context
	read bool
}

func (c *endsOnceRead) Err() error {
	if !c.read {
		c.read = true
		return nil
	}
	return c.Context.Err()
}

func TestAReadIsAskedAgainOnlyWhereItsTryEndedTheWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(t *testing.T, conn *nats.Conn, inbox string)
		want   error
		again  bool
	}{
		{name: "no answer came", before: func(*testing.T, *nats.Conn, string) {}, want: context.DeadlineExceeded, again: true},
		{name: "the connection closed", before: func(_ *testing.T, conn *nats.Conn, _ string) { conn.Close() }, want: nats.ErrConnectionClosed},
		{name: "nobody serves the subject", before: func(t *testing.T, conn *nats.Conn, inbox string) {
			if err := conn.PublishRequest("notifications.test.nobody-serves", inbox, nil); err != nil {
				t.Fatalf("ask a subject nobody serves: %v", err)
			}
			flushConn(t, "the request", conn)
		}, want: nats.ErrNoResponders},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(conn.Close)
			inbox := conn.NewInbox()
			replies, err := conn.SubscribeSync(inbox)
			if err != nil {
				t.Fatalf("subscribe the inbox: %v", err)
			}
			row.before(t, conn, inbox)
			client := &Client{clock: tryEndsClock{clock.Real()}}
			if reply, again, err := client.nextReply(testnats.Context(t), replies, time.Second); reply != nil || again != row.again || !errors.Is(err, row.want) {
				t.Fatalf("a wait whose try ended right after it answered = %v, asked again %t, %v; want %t, %v", reply, again, err, row.again, row.want)
			}
		})
	}
}

func TestAResendThatFailsLeavesTheAnswerToAnEarlierRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer *nats.Msg
		want   error
	}{
		{name: "answered", answer: &nats.Msg{Data: []byte("answer")}},
		{name: "answered by no responder", answer: &nats.Msg{Header: nats.Header{"Status": []string{"503"}}}, want: nats.ErrNoResponders},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject := fmt.Sprintf("notifications.test.resend-fails.%d", len(row.answer.Data))
			responder := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(responder.Close)
			asked, err := responder.SubscribeSync(subject)
			if err != nil {
				t.Fatalf("subscribe the responder: %v", err)
			}
			flushConn(t, "the responder's subscription", responder)
			clk := clocktest.New(time.Now())
			client := testServerClient(t, WithClock(clk), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
			type ownRequest struct{}
			ctx, end := context.WithCancel(context.WithValue(testnats.Context(t), ownRequest{}, true))
			defer end()
			sends := 0
			before := func(requestCtx context.Context) {
				if requestCtx.Value(ownRequest{}) == nil {
					return
				}
				if sends++; sends != 2 {
					return
				}
				first, err := asked.NextMsgWithContext(testnats.Context(t))
				if err != nil {
					t.Fatalf("take the first request: %v", err)
				}
				if err := first.RespondMsg(row.answer); err != nil {
					t.Fatalf("answer the first request: %v", err)
				}
				flushConn(t, "the responder's answer", responder)
				flushConn(t, "the client's connection once the answer came", client.Connection())
				end()
			}
			client.beforeConfirmedPublish.Store(&before)
			t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })

			type ended struct {
				reply *nats.Msg
				err   error
			}
			ends := make(chan ended, 1)
			began := clk.Now()
			go func() {
				reply, err := client.requestRead(ctx, subject, nil, leaderReadTry)
				ends <- ended{reply, err}
			}()
			clk.AwaitArmedAt(t, "the read's wait before it asks again", began.Add(time.Second))
			clk.Advance(time.Second)
			got := testwait.Receive(t, "the read to end", ends)
			if !errors.Is(got.err, row.want) || (got.err == nil) != (row.want == nil) || (got.err == nil && string(got.reply.Data) != "answer") {
				t.Fatalf("a read whose first request was %s before its second failed (%d sends) answered %v, want what the first request was answered (%v)", row.name, sends, got.err, row.want)
			}
		})
	}
}

type confirmedRequestForm struct {
	name    string
	prefix  string
	setUp   func(t *testing.T, owner *Client) (served func(t *testing.T, client *Client) int)
	call    func(ctx context.Context, client *Client) error
	retries bool
	mark    func(context.Context) context.Context
}

func (f confirmedRequestForm) marked(ctx context.Context) context.Context {
	if f.mark == nil {
		return ctx
	}
	return f.mark(ctx)
}

func confirmedRequestForms(session string) []confirmedRequestForm {
	return []confirmedRequestForm{
		{
			name:   "stored read",
			prefix: storedMessageAPI,
			setUp: func(t *testing.T, owner *Client) func(*testing.T, *Client) int {
				if _, err := owner.JS().Publish(KeptRoleSubject("flush-after-drop"), []byte(`{"copy":1}`)); err != nil {
					t.Fatalf("store a kept copy: %v", err)
				}
				reads := make(chan *nats.Msg, 64)
				if _, err := owner.Connection().ChanSubscribe(storedMessageAPI, reads); err != nil {
					t.Fatalf("subscribe the owner to the stored-message API: %v", err)
				}
				flushConn(t, "the owner's subscription to the stored-message API", owner.Connection())
				return func(t *testing.T, client *Client) int {
					reachedServer(t, client, owner)
					served := 0
					for {
						select {
						case read := <-reads:
							if bytes.Contains(read.Data, []byte(KeptRoleSubject("flush-after-drop"))) {
								served++
							}
						default:
							return served
						}
					}
				}
			},
			call: func(ctx context.Context, client *Client) error {
				_, err := client.LastStoredMessage(ctx, KeptRoleSubject("flush-after-drop"))
				return err
			},
			retries: true,
		},
		{
			name:   "stored forward",
			prefix: contracts.LegacyAgentSubject(session),
			setUp: func(_ *testing.T, owner *Client) func(*testing.T, *Client) int {
				return func(t *testing.T, client *Client) int {
					if client.Connection().IsConnected() {
						if _, err := client.JS().Publish(KeptRoleSubject("forward-barrier"), []byte(`{}`), nats.Context(testwait.Context(t))); err != nil {
							t.Fatalf("publish the client's barrier to the stream: %v", err)
						}
					}
					_, err := owner.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(session))
					switch {
					case err == nil:
						return 1
					case errors.Is(err, nats.ErrMsgNotFound):
						return 0
					}
					t.Fatalf("read the stream's copy of the forward: %v", err)
					return 0
				}
			},
			call: func(ctx context.Context, client *Client) error {
				item := contracts.Envelope{EventID: "evt-flush-after-drop", Topic: contracts.LegacyAgentSubject(session)}
				forward, err := client.StartRequestStoredWithin(ctx, contracts.LegacyAgentSubject(session), item, "flush-after-drop-1", Keep{})
				if err != nil {
					return err
				}
				_, err = forward.Wait()
				return err
			},
		},
		{
			name:   "core request",
			prefix: "notifications.test.flush-after-drop",
			setUp: func(t *testing.T, owner *Client) func(*testing.T, *Client) int {
				var taken atomic.Int64
				if _, err := owner.Connection().Subscribe("notifications.test.flush-after-drop", func(msg *nats.Msg) {
					taken.Add(1)
					_ = msg.Respond([]byte("answer"))
				}); err != nil {
					t.Fatalf("subscribe the core responder: %v", err)
				}
				flushConn(t, "the core responder", owner.Connection())
				return func(t *testing.T, client *Client) int {
					reachedServer(t, client, owner)
					done := make(chan struct{})
					if err := owner.Connection().Barrier(func() { close(done) }); err != nil {
						t.Fatalf("queue the core request observation barrier: %v", err)
					}
					testwait.Receive(t, "queued core request observations to finish", done)
					return int(taken.Load())
				}
			},
			call: func(ctx context.Context, client *Client) error {
				_, err := client.RequestCore(ctx, "notifications.test.flush-after-drop", client.Connection().NewInbox(), nil)
				return err
			},
			retries: true,
		},
	}
}

func flushConn(t *testing.T, what string, conn *nats.Conn) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush %s: %v", what, err)
	}
}

func reachedServer(t *testing.T, client, owner *Client) {
	t.Helper()
	if conn := client.Connection(); conn.IsConnected() {
		flushConn(t, "the client's connection", conn)
	}
	flushConn(t, "the owner's connection", owner.Connection())
}

func TestAConfirmedRequestWhoseConnectionIsLostBeforeItsPublishSendsNothingUnderThatWatch(t *testing.T) {
	t.Parallel()
	type lossCase struct {
		form confirmedRequestForm
		down bool
	}
	var cases []lossCase
	for _, form := range confirmedRequestForms("ses_lost_before_publish") {
		cases = append(cases, lossCase{form: form})
		if form.retries {
			back, down := form, form
			back.name, back.mark = form.name+" under its caller's lock, its connection back", WithLockHeld
			down.name, down.mark = form.name+" under its caller's lock, its connection still down", WithLockHeld
			cases = append(cases, lossCase{form: back}, lossCase{form: down, down: true})
		}
	}
	for _, lost := range cases {
		form := lost.form
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			served := form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			entered, release := make(chan struct{}), make(chan struct{})
			var first, released sync.Once
			var attempts atomic.Int64
			letGo := func() { released.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			begins := func(requestCtx context.Context) {
				attempts.Add(1)
				held := false
				first.Do(func() { held = true })
				if !held {
					return
				}
				close(entered)
				<-release
				<-requestCtx.Done()
			}
			client.beforeConfirmedPublish.Store(&begins)
			t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
			reconnects := conn.Stats().Reconnects
			ctx := form.marked(testnats.Context(t))
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's confirmed publish to begin", entered)
			if lost.down {
				hold.Cut()
				t.Cleanup(hold.Restore)
				testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
					status := conn.Status()
					return status, status == nats.RECONNECTING
				})
			} else {
				hold.Drop()
				testwait.Until(t, "the client to reconnect through the hold (the last read is its reconnect count)", func() (uint64, bool) {
					count := conn.Stats().Reconnects
					return count, count > reconnects && conn.IsConnected()
				})
			}
			letGo()
			got := testwait.Receive(t, "the request's answer", answers)
			wantServed, wantAttempts := 0, int64(1)
			switch {
			case lost.down:
				if !errors.Is(got, ErrRequestLostWithConnection) || !RequestUnsent(got) || errors.Is(got, nats.ErrConnectionClosed) || ctx.Err() != nil {
					t.Errorf("a request made under its caller's lock whose connection was lost before its publish and is still down answered %v (the shared give-up came: %v), want the loss, unsent, and not nats.ErrConnectionClosed, before the shared give-up", got, ctx.Err())
				}
			case form.retries:
				wantServed, wantAttempts = 1, 2
				if got != nil || ctx.Err() != nil {
					t.Errorf("a request whose connection was lost before its publish answered %v (the shared give-up came: %v), want its reply, the request made again on the connection that came back", got, ctx.Err())
				}
			default:
				if !(errors.Is(got, ErrReconnecting) || (errors.Is(got, ErrRequestLostWithConnection) && RequestUnsent(got))) || ctx.Err() != nil {
					t.Errorf("a forward whose connection was lost before its publish answered %v (the shared give-up came: %v), want ErrReconnecting or the loss, unsent", got, ctx.Err())
				}
			}
			if took := served(t, client); took != wantServed {
				t.Errorf("the server took in the request %d times, want %d: the publish held as the connection was lost must send nothing", took, wantServed)
			}
			if began := attempts.Load(); began != wantAttempts {
				t.Errorf("the request began %d confirmed publishes, want %d: the held one, which sends nothing, and one more only for a request that makes itself again on a connection that came back", began, wantAttempts)
			}
		})
	}
}
