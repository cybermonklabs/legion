package bus_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stoppedNATS(t *testing.T) (*testnats.Server, string) {
	t.Helper()
	srv, uri := testnats.Start(t)
	srv.Stop(t)
	return srv, uri
}

func TestAnOwningClientMadeWhileTheServerIsDownCreatesTheStreamOnItsFirstConnection(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("connect owning the stream while the server is down: %v", err)
	}
	t.Cleanup(client.Close)
	if client.Connected() {
		t.Fatal("a client whose server is down reports itself connected")
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	waitFor(t, "the stream the client owns", func() bool {
		_, err := js.StreamInfo(bus.Stream)
		return err == nil
	})
}

func TestSubscriptionsMadeBeforeTheFirstConnectionDeliverAfterIt(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	owner.Close()
	srv.Stop(t)

	client, err := bus.Connect([]string{uri}, bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	t.Cleanup(client.Close)

	var streamed, core atomic.Int32
	if _, err := subscribeAllNotifications(client, func(msg *natsgo.Msg) {
		streamed.Add(1)
		_ = msg.Ack()
	}); err == nil {
		t.Fatal("a JetStream bind before the first connection reported success")
	}
	const lane = "notifications.role.background-core"
	subscribed := make(chan error, 1)
	go func() {
		_, err := client.SubscribeCore(lane, func(*natsgo.Msg) { core.Add(1) })
		subscribed <- err
	}()
	if err := testwait.Receive(t, "SubscribeCore to return without waiting for a connection the server cannot give", subscribed); err != nil {
		t.Fatalf("a core subscription before the first connection: %v", err)
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	heldClock := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	publisher, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithClock(heldClock), bus.WithPublishAcknowledgementClock(heldClock))...)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	publishOnce(t, publisher, "before-the-first-connection")
	waitFor(t, "the JetStream subscription's delivery", func() bool { return streamed.Load() > 0 })
	waitFor(t, "the core subscription's delivery", func() bool {
		_ = publisher.Publish(contracts.Envelope{
			EventID: "evt-core", Source: "agent", SourceEventID: "src-core", Topic: lane,
			DedupeKey: "core-before-the-first-connection", IssuedAt: contracts.NowMillis(),
		})
		return core.Load() > 0
	})
}

// If this test fails because it is brittle, delete it.
func TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	acknowledgements := bus.MovedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := bus.ConnectOwningStream([]string{uri},
		bus.WithConnectInBackground(),
		bus.WithPublishAcknowledgementClock(acknowledgements))
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	t.Cleanup(client.Close)
	envelope := contracts.Envelope{
		EventID: "evt-before-connect", Source: "github", SourceEventID: "src-before-connect",
		Topic:     "notifications.github.acme.widgets.push.branch.main",
		DedupeKey: "publish-before-connect", IssuedAt: contracts.NowMillis(),
	}
	deadline := acknowledgements.Now().Add(bus.PublishBound)
	published := make(chan error, 1)
	go func() { published <- client.Publish(envelope) }()
	testwait.UntilBeforeAnswer(t, "the publish to arm its deadline on the acknowledgement clock", "the publish before the first connection", published, func() ([]time.Time, bool) {
		armed := acknowledgements.Armed()
		return armed, slices.ContainsFunc(armed, deadline.Equal)
	})
	if err := bus.EndsOnlyAt(t, acknowledgements, deadline, "the publish before the first connection", published); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a publish before the first connection = %v, want its deadline passed", err)
	}

	srv.Start(t)
	waitFor(t, "the client's first connection", client.Connected)
	waitFor(t, "a publish after the first connection", func() bool {
		return client.Publish(envelope) == nil
	})
}

func TestDialInTheBackgroundRelaysACoreSubscriptionMadeBeforeItConnects(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	conn, err := bus.Dial("background-dial-test", []string{uri}, lookupOf(nil), bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("dial while the server is down: %v", err)
	}
	t.Cleanup(conn.Close)
	if conn.IsConnected() {
		t.Fatal("a connection whose server is down reports itself connected")
	}
	const subject = "agent.background-dial.frames"
	var relayed atomic.Int32
	if _, err := conn.Subscribe(subject, func(*natsgo.Msg) { relayed.Add(1) }); err != nil {
		t.Fatalf("subscribe before the connection connects: %v", err)
	}

	srv.Start(t)
	waitFor(t, "the connection's first connection", conn.IsConnected)
	publisher := testnats.Connect(t, uri)
	waitFor(t, "the relayed message", func() bool {
		_ = publisher.Publish(subject, []byte("frame"))
		_ = publisher.Flush()
		return relayed.Load() > 0
	})
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it changes something the whole process shares: it calls t.Setenv (the two seed variables, in unsetNkeyEnvironment).
func TestConfigurationErrorsStillFailTheConstructorInTheBackground(t *testing.T) {
	unsetNkeyEnvironment(t)
	local := []string{"nats://127.0.0.1:1"}
	cases := []struct {
		name        string
		urls        []string
		environment map[string]string
		want        string
	}{
		{"an unusable seed", local, map[string]string{"NATS_NKEY_SEED": "hunter2"}, "NATS_NKEY_SEED does not hold a valid nkey seed"},
		{"another machine's server", []string{"nats://nats.example.test:4222"}, nil, bus.ErrRemoteNATS.Error()},
		{"a proxy that is not an address", local, map[string]string{bus.SOCKS5ProxyEnvVar: "127.0.0.1", bus.AllowRemoteEnvVar: "1"}, bus.SOCKS5ProxyEnvVar},
	}
	constructors := map[string]func(urls []string, environment func(string) (string, bool)) error{
		"Connect": func(urls []string, environment func(string) (string, bool)) error {
			client, err := bus.Connect(urls, bus.WithEnvironment(environment), bus.WithConnectInBackground())
			if err == nil {
				client.Close()
			}
			return err
		},
		"ConnectOwningStream": func(urls []string, environment func(string) (string, bool)) error {
			client, err := bus.ConnectOwningStream(urls, bus.WithEnvironment(environment), bus.WithConnectInBackground())
			if err == nil {
				client.Close()
			}
			return err
		},
		"Dial": func(urls []string, environment func(string) (string, bool)) error {
			conn, err := bus.Dial("background-config-test", urls, environment, bus.WithConnectInBackground())
			if err == nil {
				conn.Close()
			}
			return err
		},
	}
	for _, tc := range cases {
		for name, construct := range constructors {
			started := time.Now()
			err := construct(tc.urls, lookupOf(tc.environment))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s with %s: %v, want a refusal naming %q", name, tc.name, err, tc.want)
			}
			if elapsed := time.Since(started); elapsed >= time.Second {
				t.Fatalf("%s with %s took %s to fail: it dialled", name, tc.name, elapsed)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it changes something the whole process shares: it calls t.Setenv (the two seed variables, in unsetNkeyEnvironment).
func TestARefusedCredentialIsLoggedOnceAMinuteAndRetried(t *testing.T) {
	unsetNkeyEnvironment(t)
	_, allowed := testnats.User(t)
	refused, _ := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, allowed)
	logs := captureBusLogs()
	const refusal = "envoy nats authorization refused"
	clock := &reconnectErrClock{now: time.Now()}
	judgments := clocktest.New(time.Now())
	name := "refusal-test-" + t.Name()
	client, err := bus.Connect([]string{uri},
		bus.WithName(name),
		bus.WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": refused})),
		bus.WithReconnectErrClock(clock.Now),
		bus.WithRefusalReportClock(judgments),
		bus.WithConnectInBackground(),
		bus.WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect with a refused credential: %v", err)
	}
	t.Cleanup(client.Close)
	judged := func(what string) {
		t.Helper()
		next := judgments.Now().Add(time.Second)
		judgments.AwaitArmedAt(t, "the report of the refusals to wait for its next reading", next)
		judgments.Set(next)
		judgments.AwaitArmedAt(t, what, next.Add(time.Second))
	}

	// nats.go clears the first connect's refusal when its reconnect loop starts and holds none until
	// that loop's first attempt is refused, a reconnect wait later; from then on every reading finds one.
	waitFor(t, "nats.go's reconnect loop to hold the server's refusal as the connection's last error", func() bool {
		conn := client.Connection()
		if conn.Stats().Reconnects == 0 {
			return false
		}
		err := conn.LastError()
		return err != nil && strings.Contains(strings.ToLower(err.Error()), "authorization violation")
	})
	judged("the report to read the refusal")
	if line := logs.lineAt("ERROR", refusal); line == "" || !strings.Contains(strings.ToLower(line), "authorization violation") {
		t.Fatalf("the refusal is not an ERROR naming the server's answer:\n%s", logs.String())
	}
	for n := 1; n <= 5; n++ {
		judged(fmt.Sprintf("the report's reading %d after the refusal's line", n))
	}
	waitFor(t, "the connection's writer to have written the lines its callbacks handed it", callbackLinesWritten)
	if got := logs.count(name, refusal); got != 1 {
		t.Fatalf("%d refusal lines within a minute, want 1:\n%s", got, logs.String())
	}
	if client.Conn.IsClosed() {
		t.Fatal("the client gave its connection up over a refused credential")
	}
	clock.Advance(time.Minute)
	judged("the report's reading once a minute has passed")
	waitFor(t, "the next minute's refusal line", func() bool { return logs.count(name, refusal) == 2 })
	if client.Connected() {
		t.Fatal("a client whose credential is refused reports itself connected")
	}
}

func TestASilentCutIsNoticedWithinSecondsAndHealsWhenTrafficResumes(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithSilentCutDetection())...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	waitFor(t, "the client's connection", client.Connected)
	if conn := client.Connection(); conn.Opts.PingInterval != bus.SilentCutPingInterval || conn.Opts.MaxPingsOut != bus.SilentCutMaxPingsOut {
		t.Fatalf("the connection pings every %s with %d out at most, want WithSilentCutDetection's %s and %d", conn.Opts.PingInterval, conn.Opts.MaxPingsOut, bus.SilentCutPingInterval, bus.SilentCutMaxPingsOut)
	}

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)
	waitFor(t, "the client to read its connection lost in the silent cut", func() bool { return !client.Connected() })

	thaw()
	waitFor(t, "the client to reconnect once the traffic moves again", client.Connected)
}
