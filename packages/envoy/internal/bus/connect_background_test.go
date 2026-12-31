package bus_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
	owner, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	durable := allNotificationsDurable(t, owner, "before-the-first-connection", natsgo.DeliverNewPolicy)
	owner.Close()
	srv.Stop(t)

	client, err := bus.Connect([]string{uri}, bus.WithConnectInBackground())
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	t.Cleanup(client.Close)

	var streamed, core atomic.Int32
	if _, err := client.Subscribe(bus.PushConsumer{Stream: bus.Stream, Name: durable}, func(msg *natsgo.Msg) {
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
	publisher, err := bus.Connect([]string{uri})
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

type shortAcknowledgementClock time.Duration

func (c shortAcknowledgementClock) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, time.Duration(c))
}

// If this test fails because it is brittle, delete it.
func TestAPublishBeforeTheFirstConnectionFailsWithinItsOwnDeadline(t *testing.T) {
	t.Parallel()
	srv, uri := stoppedNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri},
		bus.WithConnectInBackground(),
		bus.WithPublishAcknowledgementClock(shortAcknowledgementClock(300*time.Millisecond)))
	if err != nil {
		t.Fatalf("connect while the server is down: %v", err)
	}
	t.Cleanup(client.Close)
	envelope := contracts.Envelope{
		EventID: "evt-before-connect", Source: "github", SourceEventID: "src-before-connect",
		Topic:     "notifications.github.acme.widgets.push.branch.main",
		DedupeKey: "publish-before-connect", IssuedAt: contracts.NowMillis(),
	}
	started := time.Now()
	err = client.Publish(envelope)
	elapsed := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a publish before the first connection = %v, want its deadline passed", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("a publish before the first connection took %s, past its 300ms deadline", elapsed)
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

// DialContext ends a connect that is still dialling once its context ends, with the context's
// error, rather than after its ten tries a second apart: a caller that stops meanwhile is not held
// for them, and gets no connection after it stopped (cmd/listener's reopen of the lease's bucket).
// Here every dial is refused, as the relay of a stopped server refuses it.
func TestDialContextEndsAConnectStillDiallingWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	_, uri := stoppedNATS(t)
	ctx, cancel := context.WithCancel(t.Context())
	stop := time.AfterFunc(300*time.Millisecond, cancel)
	t.Cleanup(func() { stop.Stop() })
	began := time.Now()
	conn, err := bus.DialContext(ctx, "dial-context-test", []string{uri}, lookupOf(nil))
	took := time.Since(began)
	if err == nil {
		conn.Close()
		t.Fatal("DialContext connected to a stopped server")
	}
	if !errors.Is(err, context.Canceled) || took > 2*time.Second {
		t.Fatalf("DialContext ended %v after %s, want the context's cancel within 2s of its start", err, took)
	}
}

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
	name := "refusal-test-" + t.Name()
	client, err := bus.Connect([]string{uri},
		bus.WithName(name),
		bus.WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": refused})),
		bus.WithReconnectErrClock(clock.Now),
		bus.WithConnectInBackground(),
		bus.WithLogger(logs.logger))
	if err != nil {
		t.Fatalf("connect with a refused credential: %v", err)
	}
	t.Cleanup(client.Close)

	waitFor(t, "the refusal's line", func() bool { return logs.count(name, refusal) > 0 })
	if line := logs.lineAt("ERROR", refusal); line == "" || !strings.Contains(strings.ToLower(line), "authorization violation") {
		t.Fatalf("the refusal is not an ERROR naming the server's answer:\n%s", logs.String())
	}
	time.Sleep(3500 * time.Millisecond)
	if got := logs.count(name, refusal); got != 1 {
		t.Fatalf("%d refusal lines within a minute, want 1:\n%s", got, logs.String())
	}
	if client.Conn.IsClosed() {
		t.Fatal("the client gave its connection up over a refused credential")
	}
	clock.Advance(time.Minute)
	waitFor(t, "the next minute's refusal line", func() bool { return logs.count(name, refusal) == 2 })
	if client.Connected() {
		t.Fatal("a client whose credential is refused reports itself connected")
	}
}

func TestASilentCutIsNoticedWithinSecondsAndHealsWhenTrafficResumes(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.WithSilentCutDetection())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	waitFor(t, "the client's connection", client.Connected)

	thaw := srv.Freeze(t)
	t.Cleanup(thaw)
	cut := time.Now()
	for client.Connected() {
		if time.Since(cut) > 5*time.Second {
			t.Fatalf("the client still reads connected %s into a silent cut", time.Since(cut))
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("the cut was noticed %s after it began", time.Since(cut))

	thaw()
	waitFor(t, "the client to reconnect once the traffic moves again", client.Connected)
}
