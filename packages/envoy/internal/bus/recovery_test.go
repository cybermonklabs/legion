package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	return testnats.Start(t)
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	testwait.Until(t, desc, func() (struct{}, bool) { return struct{}{}, cond() })
}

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

func callbackDispatchersIdle() bool {
	dispatchers := 0
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, bus.CallbackLinesWriterName+"(") {
			return false
		}
		if !strings.Contains(trace, ".(*asyncCallbacksHandler).asyncCBDispatcher(") {
			continue
		}
		dispatchers++
		if traceState(trace) != "sync.Cond.Wait" {
			return false
		}
	}
	return dispatchers > 0
}

func traceState(trace string) string {
	header, _, _ := strings.Cut(trace, "\n")
	_, state, _ := strings.Cut(header, "[")
	state, _, _ = strings.Cut(state, "]")
	state, _, _ = strings.Cut(state, ",")
	return state
}

func callbackLinesWritten() bool {
	for _, trace := range goroutinetest.Traces() {
		if strings.Contains(trace, bus.CallbackLinesWriterName+"(") {
			return false
		}
	}
	return true
}

func subscriptionsOn(t *testing.T, srv *testnats.Server, subject string) []string {
	t.Helper()
	endpoint := srv.MonitorURL() + "/subsz?subs=1&test=" + url.QueryEscape(subject)
	response, err := http.Get(endpoint)
	if err != nil {
		t.Fatalf("read %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	var subsz struct {
		Subscriptions []struct {
			Subject string `json:"subject"`
			CID     uint64 `json:"cid"`
		} `json:"subscriptions_list"`
	}
	if err := json.NewDecoder(response.Body).Decode(&subsz); err != nil {
		t.Fatalf("decode the subscriptions on %s: %v", subject, err)
	}
	held := make([]string, 0, len(subsz.Subscriptions))
	for _, subscription := range subsz.Subscriptions {
		held = append(held, fmt.Sprintf("%s (connection %d)", subscription.Subject, subscription.CID))
	}
	return held
}

func awaitOneSubscriptionOn(t *testing.T, srv *testnats.Server, subject string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to hold one subscription on %s", subject), func() ([]string, bool) {
		held := subscriptionsOn(t, srv, subject)
		return held, len(held) == 1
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

func deliverSubjectOf(t *testing.T, client *bus.Client, durable string) string {
	t.Helper()
	info, err := client.JS().ConsumerInfo(bus.Stream, durable)
	if err != nil {
		t.Fatalf("read the durable %s: %v", durable, err)
	}
	if info.Config.DeliverSubject == "" {
		t.Fatalf("the durable %s delivers to no subject", durable)
	}
	return info.Config.DeliverSubject
}

func failIfReturned[A any](t *testing.T, call, what string, answered <-chan A) {
	t.Helper()
	select {
	case answer := <-answered:
		t.Fatalf("%s returned before %s, and answered %+v", call, what, answer)
	default:
	}
}

func allNotificationsDurable(t *testing.T, client *bus.Client, durable string, policy natsgo.DeliverPolicy) string {
	t.Helper()
	config := natsgo.ConsumerConfig{
		Durable:        durable,
		DeliverSubject: client.Connection().NewInbox(),
		DeliverPolicy:  policy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s: %v", durable, err)
	}
	return durable
}

func subscribeAllNotifications(t *testing.T, client *bus.Client, name string, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	durable := allNotificationsDurable(t, client, name, natsgo.DeliverNewPolicy)
	sub, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: durable}, handler)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	return sub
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

	if client.CoreSubOK() {
		t.Fatal("CoreSubOK is true before SubscribeCore")
	}
	var received atomic.Int32
	const subject = "notifications.team.core-sub-ok"
	returned, err := client.SubscribeCore(subject, func(*natsgo.Msg) { received.Add(1) }, "core-sub-ok")
	if err != nil {
		t.Fatalf("subscribe core: %v", err)
	}
	if !client.CoreSubOK() {
		t.Fatal("CoreSubOK is false after SubscribeCore")
	}

	client.Conn.Close()
	waitFor(t, "the client to bind a replacement core subscription", client.CoreSubOK)
	if returned.IsValid() {
		t.Fatal("the handle SubscribeCore returned is still valid after its connection closed; the test proves nothing")
	}
	waitFor(t, "the replacement core subscription to deliver", func() bool {
		if err := publisher.Publish(subject, []byte("recovered")); err != nil {
			t.Fatalf("publish: %v", err)
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush: %v", err)
		}
		return received.Load() > 0
	})
}

// A client whose JetStream registration cannot bind, since another connection holds its durable
// bound (waitOutHeldDurable), keeps that registration unbound while its core subscription already
// delivers. A recovery onto a new connection in that window must restore the core subscription
// though the durable still refuses the bind: nothing else re-subscribes it.
func TestACoreSubscriptionRecoversWhileTheJetStreamOneCannotBind(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	publisher := testnats.Connect(t, uri)
	defer publisher.Close()
	waitOutHeldDurable(t, client, uri)

	var received atomic.Int32
	if _, err := client.SubscribeCore("notifications.role.held-durable", func(*natsgo.Msg) { received.Add(1) }); err != nil {
		t.Fatalf("subscribe core role lane: %v", err)
	}

	client.Conn.Close()
	waitFor(t, "core role subscription to recover beside a durable that refuses the bind", func() bool {
		if err := publisher.Publish("notifications.role.held-durable", []byte("recovered")); err != nil {
			t.Fatalf("publish to the core role lane: %v", err)
		}
		if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the core role publish: %v", err)
		}
		return received.Load() > 0
	})
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
	}
}

// The reconnect hooks re-point state no subscription holds, a listener's interest, session and
// role stores among it, at the connection the bus now has. That state is read whether or not a
// registration of the client can bind, and a JetStream one whose durable another connection holds
// bound cannot, so the hooks run once at each reconnect and on each replacement connection
// whatever that restore returned: gated on it, a replaced connection left every store on the
// closed one until the durable bound.
func TestReconnectHooksRunWhileTheDurableCannotBind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reconnect func(*bus.Client) error
	}{
		{name: "in place", reconnect: func(client *bus.Client) error { return client.Conn.ForceReconnect() }},
		{name: "replaced connection", reconnect: func(client *bus.Client) error {
			client.Conn.Close()
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, uri := startNATS(t)
			clientLogs := captureBusLogs()
			start := time.Now()
			clock := clocktest.New(start)
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			waitOutHeldDurable(t, client, uri)
			hooked := make(chan *natsgo.Conn, 8)
			client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
				hooked <- conn
				return nil
			})
			logs := clientLogs.fromHere()
			if err := tc.reconnect(client); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			if conn := testwait.Receive(t, "the reconnect hook to run while the durable refuses the bind", hooked); conn != client.Conn {
				t.Fatal("the reconnect hook ran on a connection the client no longer has")
			}
			if client.SubOKForTest() {
				t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
			}
			now := start
			for _, backOff := range recoveryBackOffs[:2] {
				now = now.Add(backOff)
				clock.AwaitArmedAt(t, fmt.Sprintf("the recovery's back-off ending %s after the reconnect", now.Sub(start)), now)
				clock.Set(now)
			}
			waitFor(t, "the recovery's third attempt at the refused restore", func() bool {
				return slices.Contains(logs.attempts("ERROR", "envoy nats recovery resubscribe failed"), 3)
			})
			if runs := len(hooked); runs != 0 {
				t.Fatalf("the reconnect hook ran %d more time(s) for one reconnect", runs)
			}
			if line := logs.lineAt("ERROR", "consumer is already bound"); !strings.Contains(line, "resubscribe failed") {
				t.Fatalf("the refused restore was not logged as a resubscribe failure at ERROR; first ERROR line: %q", logs.errorLine())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestReconnectHooksRunOneAtATimeOnceForEachEventBetweenRuns(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	clientLogs := captureBusLogs()
	start := time.Now()
	clock := clocktest.New(start)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	waitOutHeldDurable(t, client, uri)
	var runs, running, mostAtOnce atomic.Int32
	entered := make(chan uint64, 8)
	release := make(chan struct{}, 8)
	defer close(release)
	ended := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		runs.Add(1)
		now := running.Add(1)
		for most := mostAtOnce.Load(); now > most; most = mostAtOnce.Load() {
			if mostAtOnce.CompareAndSwap(most, now) {
				break
			}
		}
		entered <- goroutinetest.ID()
		<-release
		running.Add(-1)
		ended <- struct{}{}
		return nil
	})

	client.Conn.Close()
	recovery := testwait.Receive(t, "the hooks to run on the connection the recovery dialed", entered)
	release <- struct{}{}
	testwait.Receive(t, "the run on the connection the recovery dialed to end", ended)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the replacement in place: %v", err)
	}
	testwait.Receive(t, "the hooks to run for the in-place reconnect", entered)
	backoff := start.Add(recoveryBackOffs[0])
	clock.AwaitArmedAt(t, "the recovery's back-off after its first attempt", backoff)
	clock.Set(backoff)
	header := fmt.Sprintf("goroutine %d [sync.Mutex.Lock", recovery)
	testwait.Until(t, "the recovery's next attempt to wait in rewatch for the reconnect's run (the last read is its goroutine)", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.HasPrefix(trace, fmt.Sprintf("goroutine %d ", recovery)) {
				return trace, strings.HasPrefix(trace, header) && strings.Contains(trace, "/internal/bus.(*Client).rewatch(")
			}
		}
		return "the recovery's goroutine has returned", false
	})
	release <- struct{}{}
	testwait.Receive(t, "the reconnect's run to end", ended)
	afterRun := clientLogs.fromHere()
	next := backoff.Add(recoveryBackOffs[1])
	clock.AwaitArmedAt(t, "the recovery's back-off after its attempt during the reconnect's run", next)
	clock.Set(next)
	waitFor(t, "a recovery attempt begun after the reconnect's run to log its refused restore", func() bool {
		begun := afterRun.attempts("INFO", "envoy nats recovery attempt")
		return len(begun) > 0 && slices.Contains(afterRun.attempts("ERROR", "envoy nats recovery resubscribe failed"), begun[0])
	})
	if got, most := runs.Load(), mostAtOnce.Load(); got != 2 || most != 1 {
		t.Fatalf("the hooks ran %d time(s) for two connection events between runs, at most %d at once; want 2 runs, one at a time", got, most)
	}
	if client.SubOKForTest() {
		t.Fatal("SubOKForTest reports the durable bound while another connection holds it")
	}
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

// If this test fails because it is brittle, delete it.
func TestAConnectionThatClosesAsARecoveryEndsIsRecovered(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	closes := make(chan uint64, 4)
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClosedHook(func() { closes <- goroutinetest.ID() }), bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	running := make(chan *natsgo.Conn, 1)
	finish := make(chan struct{})
	var runs atomic.Int32
	client.AddReconnectHook(func(_ context.Context, conn *natsgo.Conn) error {
		if runs.Add(1) == 1 {
			running <- conn
			<-finish
		}
		return nil
	})

	client.Conn.Close()
	dialed := testwait.Receive(t, "the recovery to run the hooks on the connection it dialed", running)
	testwait.Receive(t, "the client's handling of the first connection's close", closes)
	dialed.Close()
	callbacks := testwait.Receive(t, "the client's handling of the close of the connection the recovery dialed", closes)
	header := fmt.Sprintf("goroutine %d ", callbacks)
	started := fmt.Sprintf("created by %s in goroutine %d\n", bus.RunEventWorkName, callbacks)
	waitFor(t, "the closed connection's recovery to return, the first recovery still running", func() bool {
		return !slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
			return strings.HasPrefix(trace, header) || strings.Contains(trace, started)
		})
	})
	close(finish)
	waitForRecovery(t, clock, "the client to replace the connection that closed as the recovery ended", client.Connected)
	if client.Conn == dialed {
		t.Fatal("the client still holds the connection that closed")
	}
}

// reconnect hooks do not wait for it. A reconnect can lose that request, the consumer lookup a
// bind without nats.SkipConsumerLookup sends, which JetStream then waits out for 10 s; a restore
// that waited for the bind left the state the hooks move on the old watchers for those 10 s.
func TestAnInPlaceReconnectDoesNotWaitForABindInFlight(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	proxy := startRelayProxy(t, uri)
	sent := startSentRecorder(t, proxy.url())
	clientLogs := captureBusLogs()
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{sent.url()}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithClock(clock), bus.WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	const consumer = "bind-in-flight"
	deliverSubject := natsgo.NewInbox()
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        consumer,
		DeliverSubject: deliverSubject,
		AckPolicy:      natsgo.AckExplicitPolicy,
		FilterSubjects: bus.StreamSubjects(),
	}); err != nil {
		t.Fatalf("add the durable: %v", err)
	}
	var bindReturned atomic.Bool
	hooked := make(chan bool, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- bindReturned.Load()
		return nil
	})
	const subject, markerSubject = "notifications.github.test.bind-in-flight", "notifications.github.test.bind-in-flight-marker"
	var delivered, markers atomic.Int32
	bound := make(chan error, 1)

	logs := clientLogs.fromHere()
	proxy.arm("$JS.API.CONSUMER.INFO.")
	go func() {
		_, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: consumer}, func(msg *natsgo.Msg) {
			if msg.Subject == markerSubject {
				markers.Add(1)
			} else {
				delivered.Add(1)
			}
			_ = msg.Ack()
		})
		bindReturned.Store(true)
		bound <- err
	}()
	waitFor(t, "the bind's consumer lookup to reach the link", func() bool {
		failIfReturned(t, "the bind", "its consumer lookup reached the link", bound)
		select {
		case <-proxy.swallowed:
			return true
		default:
			return false
		}
	})
	reply := sent.lastReplyTo(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer)
	proxy.drop()

	if returned := testwait.Receive(t, "the reconnect hooks to run", hooked); returned {
		t.Fatalf("the reconnect hooks ran once the bind in flight had given up (%v); want them run while it was still in flight", testwait.Receive(t, "the bind's error", bound))
	}
	admin := testnats.Connect(t, uri)
	unserved := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	err = testwait.Until(t, "the bind whose lookup was lost to return once the lookup is answered", func() (error, bool) {
		select {
		case err := <-bound:
			return err, true
		default:
		}
		if err := admin.Publish(reply, unserved); err != nil {
			t.Fatalf("answer the lost lookup: %v", err)
		}
		return nil, false
	})
	if err == nil {
		t.Fatal("the bind whose lookup the link lost succeeded, so nothing was in flight across the reconnect")
	}

	waitForRecovery(t, clock, "the recovery to bind the registration the lost bind left", client.SubOKForTest)
	data, _ := json.Marshal(map[string]string{"test": "bind-in-flight"})
	if _, err := client.JS().Publish(subject, data); err != nil {
		t.Fatalf("publish: %v", err)
	}
	waitFor(t, "the message to reach the bound registration", func() bool { return delivered.Load() >= 1 })
	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(markerSubject, data)
		return err
	}, &markers)
	if count := delivered.Load(); count != 1 {
		t.Fatalf("the message reached the handler %d times; want once, from one binding", count)
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a reconnect that left a registration to its bind in flight logged an error: %s", line)
	}
	if line := logs.lineAt("INFO", "envoy nats resubscribe left to the bind in flight"); line == "" {
		t.Fatal("the restore never logged the registration it left to the bind in flight")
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

// TestSubOKForTest_AfterSubscribe verifies SubOKForTest is true after subscribing.
func TestSubOKForTest_AfterSubscribe(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	if client.SubOKForTest() {
		t.Fatal("the client reported a healthy subscription before subscribing")
	}

	subscribeAllNotifications(t, client, "sub-ok", func(msg *natsgo.Msg) {
		_ = msg.Ack()
	})

	if !client.SubOKForTest() {
		t.Fatal("SubOKForTest should be true after Subscribe")
	}
}

func TestRecovery_AtMostOneSubscription(t *testing.T) {
	t.Parallel()
	srv, uri := startNATS(t)
	clock := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithClock(clock))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()

	const marker = "notifications.github.test.dedup-marker"
	var received, markers atomic.Int32
	subscribeAllNotifications(t, client, "dedup-sub-test", func(msg *natsgo.Msg) {
		if msg.Subject == marker {
			markers.Add(1)
		} else {
			received.Add(1)
		}
		_ = msg.Ack()
	})
	deliverSubject := deliverSubjectOf(t, client, "dedup-sub-test")

	client.Conn.Close()
	waitForRecovery(t, clock, "first recovery", client.SubOKForTest)

	client.Conn.Close()
	waitForRecovery(t, clock, "second recovery", client.SubOKForTest)

	received.Store(0)
	data, _ := json.Marshal(map[string]string{"test": "dedup"})
	_, err = client.JS().Publish("notifications.github.test.dedup", data)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	waitFor(t, "message delivered", func() bool {
		return received.Load() >= 1
	})

	awaitMarkerAfterDelivery(t, srv, deliverSubject, func() error {
		_, err := client.JS().Publish(marker, data)
		return err
	}, &markers)
	if count := received.Load(); count != 1 {
		t.Fatalf("expected exactly 1 delivery (at-most-one subscription), got %d", count)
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

func closedConnectionIsReplacedOnce(t *testing.T, through func(uri string) []bus.ConnectOption) {
	srv, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	const name = "replaced-once"
	byName := serverConnections(t, srv)
	connections := func() int {
		t.Helper()
		return len(byName()[name])
	}
	settle := func(want int, when string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d connection(s) open %s", want, when), func() (int, bool) {
			open := connections()
			return open, open == want
		})
	}

	logs := captureBusLogs()
	options := bus.Answered(t, bus.WithReplicas(1), bus.WithName(name), bus.WithLogger(logs.logger))
	if through != nil {
		options = append(options, through(uri)...)
	} else {
		options = append(options, bus.WithEnvironment(lookupOf(nil)))
	}
	client, err := bus.ConnectOwningStream([]string{uri}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	var mu sync.Mutex
	arrived := map[string]int{}
	if _, err := observer.Subscribe("notifications.github.acme.widgets.push.branch.main", func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil {
			mu.Lock()
			arrived[item.DedupeKey]++
			mu.Unlock()
		}
	}); err != nil {
		t.Fatalf("observer subscribe: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("observer flush: %v", err)
	}
	arrivals := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return arrived[key]
	}
	publishOnce(t, client, "before-the-close")

	const maxRounds = 5
	rounds := 0
	for logs.count(name, "envoy nats discarded a second replacement connection") == 0 {
		if rounds == maxRounds {
			t.Fatalf("in %d closes the publish never raced the recovery to replace the connection", maxRounds)
		}
		rounds++
		key := fmt.Sprintf("after-close-%d", rounds)
		client.Conn.Close()
		publishOnce(t, client, key)
		waitFor(t, "the publish after the close to reach the observer", func() bool { return arrivals(key) > 0 })
		waitFor(t, fmt.Sprintf("the recovery close %d started to end", rounds), func() bool {
			return logs.count(name, "envoy nats recovery successful") == rounds
		})
		settle(1, "once the publish and the recovery have replaced the closed one")
		if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("observer flush: %v", err)
		}
		done := make(chan struct{})
		if err := observer.Barrier(func() { close(done) }); err != nil {
			t.Fatalf("queue the publish observation barrier: %v", err)
		}
		testwait.Receive(t, "queued publish observations to finish", done)
		if got := arrivals(key); got != 1 {
			t.Fatalf("the publish after close %d arrived %d times, want 1", rounds, got)
		}
	}
	t.Logf("close %d raced: the publish and the recovery each replaced the closed connection", rounds)
	waitFor(t, "every nats.go callback dispatcher to have run what it was handed", callbackDispatchersIdle)
	for _, msg := range []string{"envoy nats connection closed", "envoy nats disconnected", "envoy nats recovery attempt"} {
		if got := logs.count(name, msg); got != rounds {
			t.Errorf("%d %q records after %d close(s), want one each: the discarded connection's callbacks ran", got, msg, rounds)
		}
	}
	if got := logs.count(name, "envoy nats recovery: already healthy"); got != 0 {
		t.Errorf("%d %q records, want none: the discarded connection's close started a recovery", got, "envoy nats recovery: already healthy")
	}

	observer.Close()
	client.Close()
	settle(0, "after Close")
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
