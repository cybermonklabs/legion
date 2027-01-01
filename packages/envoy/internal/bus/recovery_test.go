package bus_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testsocks5"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

var recoveryBackOffs = func() []time.Duration {
	var backOffs []time.Duration
	for d := bus.RecoveryFirstBackoff; ; d = min(d*2, bus.RecoveryMaxBackoff) {
		backOffs = append(backOffs, d)
		if d >= bus.RecoveryMaxBackoff {
			return backOffs
		}
	}
}()

var recoveryMoments = struct {
	sync.Mutex
	stood map[*clocktest.Fake]*[]time.Time
}{stood: map[*clocktest.Fake]*[]time.Time{}}

func momentsStoodOn(t *testing.T, clock *clocktest.Fake) *[]time.Time {
	recoveryMoments.Lock()
	defer recoveryMoments.Unlock()
	stood, kept := recoveryMoments.stood[clock]
	if !kept {
		stood = new([]time.Time)
		recoveryMoments.stood[clock] = stood
		t.Cleanup(func() {
			recoveryMoments.Lock()
			defer recoveryMoments.Unlock()
			delete(recoveryMoments.stood, clock)
		})
	}
	return stood
}

func waitForRecovery(t *testing.T, clock *clocktest.Fake, desc string, cond func() bool) {
	t.Helper()
	stood := momentsStoodOn(t, clock)
	stand := func(at time.Time) {
		if !slices.ContainsFunc(*stood, at.Equal) {
			*stood = append(*stood, at)
		}
	}
	isBackOffEnd := func(end time.Time) bool {
		return slices.ContainsFunc(*stood, func(at time.Time) bool { return slices.Contains(recoveryBackOffs, end.Sub(at)) })
	}
	waitFor(t, desc, func() bool {
		if cond() {
			return true
		}
		clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			stand(now)
			*stood = slices.DeleteFunc(*stood, func(at time.Time) bool { return now.Sub(at) > bus.RecoveryMaxBackoff })
			end := slices.IndexFunc(armed, isBackOffEnd)
			if end < 0 {
				return now, false
			}
			for _, passed := range armed[:end+1] {
				stand(passed)
			}
			return armed[end], true
		})
		return false
	})
}

func awaitMarkerAfterDelivery(t *testing.T, srv *testnats.Server, deliverSubject string, publish func() error, markers *atomic.Int32) {
	t.Helper()
	awaitOneSubscriptionOn(t, srv, deliverSubject)
	if err := publish(); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	waitFor(t, "the marker published after the message to reach the handler", func() bool { return markers.Load() >= 1 })
}

func TestPublishBoundsReconnectWhenNATSUnavailable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		topic string
	}{
		{name: "jetstream", topic: "notifications.github.acme.widgets.timeout"},
		{name: "core", topic: "notifications.role.legion-timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := startNATS(t)
			start := time.Now()
			clock := clocktest.New(start)
			dialClock := clocktest.New(start)
			options := bus.Answered(t, bus.WithClock(clock), bus.WithPublishAcknowledgementClock(clock), bus.WithDialClock(dialClock))
			client, err := bus.CallOnDialClock(t, dialClock, "the constructor", func() (*bus.Client, error) {
				return bus.ConnectOwningStream([]string{uri}, options...)
			})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			dialStart := dialClock.Now()

			srv.Terminate(t)
			client.Conn.Close()

			result := make(chan error, 1)
			go func() {
				result <- client.Publish(contracts.Envelope{
					EventID:        "evt-publish-reconnect-timeout-" + tc.name,
					Source:         "agent",
					SourceEventID:  "source-publish-reconnect-timeout-" + tc.name,
					Topic:          tc.topic,
					DedupeKey:      "publish-reconnect-timeout-" + tc.name,
					IssuedAt:       contracts.NowMillis(),
					PayloadSummary: "timeout",
					TraceID:        "trace-publish-reconnect-timeout-" + tc.name,
				})
			}()

			deadline := start.Add(bus.PublishBound)
			clock.AwaitArmedCountAt(t, "the publish's bounds", deadline, 2)
			for wait := bus.ConnectRetryWait; wait < bus.PublishBound; wait += bus.ConnectRetryWait {
				at := dialStart.Add(wait)
				dialClock.AwaitArmedAt(t, fmt.Sprintf("the replacement dial's wait %s past the dial clock's moment once NATS was gone", wait), at)
				bus.RequireNothingYet(t, result, "the publish's end")
				dialClock.Set(at)
			}
			err = bus.EndsOnlyAt(t, clock, deadline, "the publish's bound", result)
			if err == nil {
				t.Fatal("publish unexpectedly succeeded without NATS")
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("publish error %q is not its bound's: the replacement dial ended it first", err)
			}
		})
	}
}

func TestCoreSubOKReportsTheReplacementAfterTheClientReplacesAClosedConnection(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.Connect([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	if client.CoreSubOK("notifications.team.core-sub-ok") {
		t.Fatal("CoreSubOK is true before SubscribeCore")
	}
	var received atomic.Int32
	const subject = "notifications.team.core-sub-ok"
	returned, err := client.SubscribeCore(subject, func(*natsgo.Msg) { received.Add(1) }, "core-sub-ok")
	if err != nil {
		t.Fatalf("subscribe core: %v", err)
	}
	if !client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK is false after SubscribeCore")
	}

	client.Conn.Close()
	waitFor(t, "the client to bind a replacement core subscription", func() bool { return client.CoreSubOK(subject) })
	if returned.IsValid() {
		t.Fatal("the handle SubscribeCore returned is still valid after its connection closed; the test proves nothing")
	}
	flushes, release := clock.WithShownDeadline(testwait.Context(t))
	t.Cleanup(release)
	waitFor(t, "the replacement core subscription to deliver", func() bool {
		if err := publisher.Publish(subject, []byte("recovered")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if err := publisher.FlushWithContext(flushes); err != nil {
			if testwait.PastGiveUp(flushes) {
				return false
			}
			t.Fatalf("flush: %v", err)
		}
		return received.Load() > 0
	})
}

// If this test fails because it is brittle, delete it.
func TestAFailedRunOfTheReconnectHooksRunsAgainWithoutAnotherConnectionEvent(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	type hookRun struct {
		conn      *natsgo.Conn
		goroutine uint64
	}
	ran := make(chan hookRun, 8)
	var runs atomic.Int32
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		ran <- hookRun{conn: conn, goroutine: goroutinetest.ID()}
		if runs.Add(1) == 1 {
			return errors.New("the first run fails")
		}
		return nil
	})

	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	var recoveryGoroutine uint64
	for run := 1; run <= 2; run++ {
		got := testwait.Receive(t, fmt.Sprintf("run %d of the reconnect hooks after an in-place reconnect whose first run failed", run), ran)
		if got.conn != client.Conn {
			t.Fatalf("run %d of the reconnect hooks was on a connection the client no longer has", run)
		}
		if run == 2 {
			recoveryGoroutine = got.goroutine
		}
	}
	if reconnects := client.Conn.Stats().Reconnects; reconnects != 1 {
		t.Fatalf("the connection reconnected %d time(s); want the one in-place reconnect, so no other connection event ran the hooks", reconnects)
	}
	waitFor(t, "the recovery that ran the hooks again to end", func() bool { return !goroutinetest.Live(recoveryGoroutine) })
	if extra := len(ran); extra != 0 {
		t.Fatalf("the reconnect hooks ran %d more time(s) after a run succeeded", extra)
	}
}

func TestReconnectHookFailureDoesNotSkipLaterHooks(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(clock), bus.WithReconnectErrClock(clock.Now))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	conn := client.Connection()
	covered := client.HookedConnectionEvents()
	firstErr := errors.New("the first reconnect hook failed")
	secondErr := errors.New("the second reconnect hook failed")
	type hookRun struct {
		pass int32
		hook int
		conn *natsgo.Conn
	}
	ran := make(chan hookRun, 16)
	var runs atomic.Int32
	var succeed atomic.Bool
	for i, hookErr := range []error{firstErr, secondErr, nil} {
		client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
			if i == 0 && runs.Add(1) == 1 {
				client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
					ran <- hookRun{pass: runs.Load(), hook: 4, conn: conn}
					return nil
				})
			}
			ran <- hookRun{pass: runs.Load(), hook: i + 1, conn: conn}
			if succeed.Load() {
				return nil
			}
			return hookErr
		})
	}

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	backoff := start.Add(bus.RecoveryFirstBackoff)
	clock.AwaitArmedAt(t, "the recovery's backoff after the hooks failed again", backoff)
	requireHooks := func(pass int32, hooks ...int) {
		t.Helper()
		for _, hook := range hooks {
			select {
			case got := <-ran:
				if got.pass != pass || got.hook != hook || got.conn != conn {
					t.Fatalf("got hook %d on pass %d, original connection %t; want hook %d on pass %d on the original connection", got.hook, got.pass, got.conn == conn, hook, pass)
				}
			default:
				t.Fatalf("hook %d did not run on pass %d", hook, pass)
			}
		}
	}
	requireHooks(1, 1, 2, 3)
	requireHooks(2, 1, 2, 4)
	if extra := len(ran); extra != 0 {
		t.Fatalf("successful hooks ran %d extra time(s) before the recovery backoff", extra)
	}
	if got := client.HookedConnectionEvents(); got != covered {
		t.Fatalf("the failed runs covered %d connection events; want %d", got, covered)
	}
	if _, hookErr := client.HookStall(); !errors.Is(hookErr, firstErr) || !errors.Is(hookErr, secondErr) {
		t.Fatalf("HookStall() error = %v; want both hook failures despite the later successful hook", hookErr)
	}

	succeed.Store(true)
	clock.Set(backoff)
	waitFor(t, "the successful retry to cover the reconnect without another connection event", func() bool {
		return client.HookedConnectionEvents() == covered+1
	})
	requireHooks(3, 1, 2)
	if got, extra := runs.Load(), len(ran); got != 3 || extra != 0 {
		t.Fatalf("the first hook ran %d time(s), with %d extra hook calls; want three attempts and no repeated successful hooks", got, extra)
	}
	if stall, hookErr := client.HookStall(); stall != 0 || hookErr != nil {
		t.Fatalf("HookStall() = (%v, %v) after the successful retry; want (0, nil)", stall, hookErr)
	}
	if current, reconnects := client.Connection(), conn.Stats().Reconnects; current != conn || reconnects != 1 {
		t.Fatalf("after recovery, original connection %t, reconnects %d; want the original connection and only the one in-place reconnect", current == conn, reconnects)
	}

	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place again: %v", err)
	}
	waitFor(t, "every hook to cover the next real reconnect", func() bool {
		return client.HookedConnectionEvents() == covered+2
	})
	requireHooks(4, 1, 2, 3, 4)
	if got, extra := runs.Load(), len(ran); got != 4 || extra != 0 {
		t.Fatalf("the first hook ran %d time(s), with %d extra hook calls; want four attempts and every hook run once on the second reconnect", got, extra)
	}
	if current, reconnects := client.Connection(), conn.Stats().Reconnects; current != conn || reconnects != 2 {
		t.Fatalf("after the next reconnect, original connection %t, reconnects %d; want the original connection and two in-place reconnects", current == conn, reconnects)
	}
}

type sentRecorder struct {
	listener net.Listener
	target   string
	relayed  string

	mu   sync.Mutex
	sent []byte
}

func startSentRecorder(t *testing.T, uri string) *sentRecorder {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse %q: %v", uri, err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	if err != nil {
		t.Fatalf("recorder listen: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &sentRecorder{listener: listener, target: server.Host, relayed: relayed.String()}
	t.Cleanup(func() { _ = listener.Close() })
	go r.serve()
	return r
}

func (r *sentRecorder) url() string { return r.relayed }

func (r *sentRecorder) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client)
	}
}

func (r *sentRecorder) relay(client net.Conn) {
	defer func() { _ = client.Close() }()
	server, err := net.Dial("tcp", r.target)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := client.Read(buf)
		if n > 0 {
			r.mu.Lock()
			r.sent = append(r.sent, buf[:n]...)
			r.mu.Unlock()
			if _, err := server.Write(buf[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *sentRecorder) lastReplyTo(t *testing.T, subject string) string {
	t.Helper()
	r.mu.Lock()
	sent := string(r.sent)
	r.mu.Unlock()
	prefix := "PUB " + subject + " "
	at := strings.LastIndex(sent, prefix)
	if at < 0 {
		t.Fatalf("no client sent a request on %s through the recorder", subject)
	}
	line := sent[at+len(prefix):]
	line, _, _ = strings.Cut(line, "\r\n")
	fields := strings.Fields(line)
	if len(fields) < 2 {
		t.Fatalf("the request on %s names no reply subject: %q", subject, line)
	}
	return fields[0]
}

func waitOutHeldDurable(t *testing.T, client *bus.Client, uri string) {
	t.Helper()
	const consumer = "held-elsewhere"
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: natsgo.NewInbox(),
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	holderConn := testnats.Connect(t, uri)
	t.Cleanup(holderConn.Close)
	holderJS, err := holderConn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("holder JetStream: %v", err)
	}
	if _, err := holderJS.Subscribe("", func(msg *natsgo.Msg) { _ = msg.Ack() }, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck()); err != nil {
		t.Fatalf("bind the durable as the other task: %v", err)
	}
	waitFor(t, "the durable to be push-bound to the other task", func() bool {
		info, err := holderJS.ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.PushBound
	})
	_, err = client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err == nil {
		t.Fatal("bound a durable another connection holds")
	}
	if !strings.Contains(err.Error(), "consumer is already bound") {
		t.Fatalf("the bind of a durable another connection holds failed for another reason: %v", err)
	}
}

func TestCoreSubscriptionsShareQueueGroup(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	first, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect first client: %v", err)
	}
	defer first.Close()
	second, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect second client: %v", err)
	}
	defer second.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()

	var received atomic.Int32
	handler := func(*natsgo.Msg) { received.Add(1) }
	const subject = "notifications.role.queue-group"
	const queue = "envoy-listener-test-machine"
	if _, err := first.SubscribeCore(subject, handler, queue); err != nil {
		t.Fatalf("subscribe first core role lane: %v", err)
	}
	if _, err := second.SubscribeCore(subject, handler, queue); err != nil {
		t.Fatalf("subscribe second core role lane: %v", err)
	}
	for name, client := range map[string]*bus.Client{"first": first, "second": second} {
		if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush %s subscription: %v", name, err)
		}
	}
	for range 3 {
		if err := publisher.Publish(subject, []byte("queued")); err != nil {
			t.Fatalf("publish queue test message: %v", err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush queue test messages: %v", err)
	}
	for _, client := range []*bus.Client{first, second} {
		if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush role deliveries: %v", err)
		}
		done := make(chan struct{})
		if err := client.Conn.Barrier(func() { close(done) }); err != nil {
			t.Fatalf("queue the role delivery barrier: %v", err)
		}
		testwait.Receive(t, "queued role deliveries to finish", done)
	}
	if got := received.Load(); got != 3 {
		t.Fatalf("received %d queued deliveries for 3 role events, want one per event", got)
	}
}

func TestDisconnectHookRunsBeforeTheReconnectHook(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	events := make(chan string, 4)
	client.AddDisconnectHook(func() { events <- "disconnected" })
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		if conn != client.Connection() {
			t.Error("reconnect hook received a stale connection")
		}
		events <- "reconnected"
		return nil
	})
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("force reconnect: %v", err)
	}
	for _, want := range []string{"disconnected", "reconnected"} {
		if got := testwait.Receive(t, "the "+want+" hook to run", events); got != want {
			t.Fatalf("hook ran %q, want %q next", got, want)
		}
	}
}

func TestDisconnectHooksRunOnlyForTheClientsOwnConnection(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	replaced := client.Connection()
	report := replaced.DisconnectErrHandler()
	replaced.SetDisconnectErrHandler(nil)
	replaced.Close()
	current := testwait.Until(t, "the client to replace its closed connection", func() (*natsgo.Conn, bool) {
		conn := client.Connection()
		return conn, conn != replaced && conn.IsConnected()
	})
	var ran atomic.Int32
	client.AddDisconnectHook(func() { ran.Add(1) })
	report(replaced, nil)
	if got := ran.Load(); got != 0 {
		t.Fatalf("the replaced connection's late disconnect ran the hook %d times, want 0", got)
	}
	current.DisconnectErrHandler()(current, nil)
	if got := ran.Load(); got != 1 {
		t.Fatalf("the client's own disconnect ran the hook %d times, want 1", got)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its rows read every goroutine of the process (callbackDispatchersIdle).
func TestAClosedConnectionIsReplacedOnceAndCloseLeavesNoneOpen(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		closedConnectionIsReplacedOnce(t, nil)
	})
	t.Run("through a SOCKS5 proxy", func(t *testing.T) {
		var proxy *testsocks5.Server
		var server string
		closedConnectionIsReplacedOnce(t, func(uri string) []bus.ConnectOption {
			server = hostOf(t, uri)
			proxy = testsocks5.Start(t, server)
			return []bus.ConnectOption{bus.WithEnvironment(proxied(proxy.Addr))}
		})
		requests := proxy.Requests()
		if len(requests) < 3 {
			t.Fatalf("the proxy received %d requests, want the first connection's and the two the raced close dialled", len(requests))
		}
		for _, request := range requests {
			if request.Address != server {
				t.Fatalf("the proxy received %+v, want every request for %s", requests, server)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestARefusedStartLeavesNoConnectionOpen(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	connections := serverConnections(t, srv)
	logs := captureBusLogs()
	const name = "refused-start"
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReplicas(3), bus.WithName(name), bus.WithLogger(logs.logger))...)
	if err == nil {
		client.Close()
		t.Fatal("a single server took the stream at three copies")
	}
	waitFor(t, "the recovery the refused start's close began to end", func() bool {
		return logs.count(name, "envoy nats recovery cancelled") > 0 || logs.count(name, "envoy nats recovery successful") > 0
	})
	if got := logs.count(name, "envoy nats recovery attempt"); got != 0 {
		t.Errorf("the recovery the refused start's close began made %d attempt(s), want none", got)
	}
	testwait.Until(t, "the server to hold no connection of the refused start (the last read is the ones it held)", func() ([]uint64, bool) {
		open := connections()[name]
		return open, len(open) == 0
	})
}
