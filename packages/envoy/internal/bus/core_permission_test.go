package bus_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	grantedRole = "notifications.role.granted"
	deniedRole  = "notifications.role.denied"
)

func grantedClient(t *testing.T) (*bus.Client, *natsgo.Conn) {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, grantedRole, "_INBOX.>").URL
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subscriber, err := bus.Dial("role-subscriber", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("connect subscriber: %v", err)
	}
	t.Cleanup(subscriber.Close)
	return client, subscriber
}

func roleEnvelope(topic string) contracts.Envelope {
	return contracts.Envelope{
		EventID:       "evt-" + topic,
		Source:        "agent",
		SourceEventID: "source-" + topic,
		Topic:         topic,
		DedupeKey:     "dedupe-" + topic,
		IssuedAt:      contracts.NowMillis(),
	}
}

// A core publish has no message id, so a refusal of its subject while it is open leaves it
// uncertain: the bus cannot send it again to learn whose refusal it was (INFRA-10477).
//
//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestPublishReportsACorePublishNATSRefusesAsUncertain(t *testing.T) {
	client, subscriber := grantedClient(t)
	received, err := subscriber.SubscribeSync(grantedRole)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}

	err = client.Publish(roleEnvelope(deniedRole))
	if !errors.Is(err, bus.ErrPublishUncertain) || errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("refused publish returned %v, want ErrPublishUncertain and not ErrPublishDenied", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+deniedRole+`"`) {
		t.Fatalf("refused publish error %q does not carry the server's violation for %s", err, deniedRole)
	}

	if err := client.Publish(roleEnvelope(grantedRole)); err != nil {
		t.Fatalf("granted publish after a denial returned %v", err)
	}
	if _, err := received.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("granted publish was not delivered: %v", err)
	}
}

func jetStreamGrantedClient(t *testing.T, allow ...string) *bus.Client {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, append([]string{"$JS.API.>", "_INBOX.>"}, allow...)...).URL
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.ConnectOwningStream([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in jetStreamGrantedClient).
func TestPublishReportsAJetStreamPublishNATSDenies(t *testing.T) {
	const topic = "notifications.dispatch.issue.ACME-1.message.created"
	envelope := contracts.Envelope{
		EventID:       "evt-jetstream-denied",
		Source:        "dispatch",
		SourceEventID: "source-jetstream-denied",
		Topic:         topic,
		DedupeKey:     "publish.jetstream.denied",
		IssuedAt:      contracts.NowMillis(),
	}

	err := jetStreamGrantedClient(t).Publish(envelope)
	if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("denied JetStream publish returned %v, want ErrPublishDenied wrapping the permissions violation", err)
	}
	if errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("denied JetStream publish returned %v, which reads as an unreachable NATS", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+topic+`"`) {
		t.Fatalf("denied JetStream publish error %q does not carry the server's violation for %s", err, topic)
	}

	granted := jetStreamGrantedClient(t, "notifications.dispatch.>")
	if err := granted.Publish(envelope); err != nil {
		t.Fatalf("granted JetStream publish returned %v", err)
	}
	if _, err := granted.JS().GetLastMsg(bus.Stream, topic); err != nil {
		t.Fatalf("the stream did not retain the granted publish: %v", err)
	}
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestStartRequestStoredToReportsAForwardNATSDenies(t *testing.T) {
	client, _ := grantedClient(t)
	started := time.Now()
	forward, err := client.StartRequestStoredTo(deniedRole, roleEnvelope(deniedRole), bus.ForwardMsgID("denied-forward", deniedRole), 2*time.Second, bus.Keep{})
	if err == nil {
		// A refusal heard on the shared connection leaves the start uncertain; the forward's wait sends
		// it again, under its message id, on a connection of its own.
		_, err = forward.Wait()
	}
	if !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("denied forward returned %v, want ErrPublishDenied", err)
	}
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("denied forward waited %s, the whole forward window", elapsed)
	}
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestAWindowRequestReportsAForwardNATSDenies(t *testing.T) {
	client, _ := grantedClient(t)
	started := time.Now()
	answered := client.WindowUntil(nil).Request(deniedRole, roleEnvelope(deniedRole), bus.RequestOptions{MsgID: bus.ForwardMsgID("denied", deniedRole), Timeout: 2 * time.Second})
	if err := testwait.Receive(t, "the denied Request to be answered", answered); !errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("denied Request answered %v, want ErrPublishDenied", err)
	}
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("denied Request waited %s, the whole timeout", elapsed)
	}
}

// A core request has no message id, so a refusal of its subject while it is open ends it at once as
// uncertain (INFRA-10477).
//
//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestARequestCoreNATSRefusesAnswersUncertainAtOnce(t *testing.T) {
	client, _ := grantedClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	started := time.Now()
	_, err := client.RequestCore(ctx, deniedRole, natsgo.NewInbox(), natsgo.Header{"Envoy-Probe": []string{"1"}})
	if !errors.Is(err, bus.ErrPublishUncertain) || errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("refused request answered %v, want ErrPublishUncertain and not ErrPublishDenied", err)
	}
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("denied request waited %s, the whole deadline", elapsed)
	}
}

func TestCoreSubOKIsFalseWhileTheServerRefusesTheResentSubscription(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "refusal-test"
		topic   = "notifications.team.refusal-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	received := make(chan string, 1)
	held, err := client.SubscribeCore(subject, func(msg *natsgo.Msg) { received <- msg.Subject }, queue)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if err := client.Conn.LastError(); err != nil {
		t.Fatalf("the server that grants %s refused it: %v", subject, err)
	}
	if !client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK is false on a server that grants the subscription")
	}

	server.Restart(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"))
	waitFor(t, "CoreSubOK to read the restarted server's refusal of the re-sent subscription", func() bool {
		return client.Connected() && !client.CoreSubOK(subject)
	})
	if !held.IsValid() {
		t.Fatal("nats.go dropped the refused subscription; the test proves nothing about a refusal it keeps valid")
	}
	if err := client.Conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("the restarted server's last error is %v, want its refusal of %s", err, subject)
	}

	server.Restart(t, granted)
	waitFor(t, "CoreSubOK once a server that grants the subscription has it again", func() bool {
		return client.Connected() && client.CoreSubOK(subject)
	})
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the re-sent subscription: %v", err)
	}
	publisher, err := bus.Dial("refusal-publisher", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	if err := publisher.Publish(topic, []byte("{}")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish: %v", err)
	}
	if got := testwait.Receive(t, "the subscription the server granted again to receive the publish", received); got != topic {
		t.Fatalf("the subscription received %s, want %s", got, topic)
	}
	if !client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK is false after the server accepted the subscription and delivered to it")
	}
}

func TestCoreSubOKIsFalseOnceAReloadRevokesTheSubscription(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "revocation-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	held, err := client.SubscribeCore(subject, func(*natsgo.Msg) {}, queue)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if !client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK is false on a server that grants the subscription")
	}

	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, "_INBOX.>")); err != nil {
		t.Fatalf("reload without the grant: %v", err)
	}
	waitFor(t, "CoreSubOK to read the reload's revocation of the subscription", func() bool {
		return !client.CoreSubOK(subject)
	})
	if !client.Connected() {
		t.Fatal("the client lost its connection to a server that only reloaded")
	}
	if !held.IsValid() {
		t.Fatal("nats.go dropped the revoked subscription; the test proves nothing about a refusal it keeps valid")
	}
	if err := client.Conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) ||
		!strings.Contains(err.Error(), `Permissions Violation for Subscription to "`+subject+`"`) {
		t.Fatalf("the server's last error is %v, want its revocation of %s", err, subject)
	}

	server.Restart(t, granted)
	waitFor(t, "CoreSubOK once a restarted server that grants the subscription has it again", func() bool {
		return client.Connected() && client.CoreSubOK(subject)
	})
}

func TestResendRefusedCoreWaitsForTheMessagesTheRevokedSubscriptionHolds(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	const (
		subject = "notifications.>"
		queue   = "resend-test"
		topic   = "notifications.team.resend-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	handled := make(chan string, 2)
	if _, err := client.SubscribeCore(subject, func(msg *natsgo.Msg) {
		entered <- struct{}{}
		<-release
		handled <- msg.Subject
	}, queue); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	flushes := testnats.Context(t)
	if err := client.Conn.FlushWithContext(flushes); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	publisher, err := bus.Dial("resend-publisher", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	for range 2 {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := publisher.FlushWithContext(flushes); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
	testwait.Receive(t, "the handler to be handed a message", entered)
	if err := client.Conn.FlushWithContext(flushes); err != nil {
		t.Fatalf("flush the client: %v", err)
	}

	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, "_INBOX.>")); err != nil {
		t.Fatalf("reload without the grant: %v", err)
	}
	waitFor(t, "CoreSubOK to read the reload's revocation", func() bool { return !client.CoreSubOK(subject) })
	sent := func(from int) int { return strings.Count(server.Log()[from:], "<<- [SUB "+subject+" ") }
	from := len(server.Log())
	if err := client.ResendRefusedCore(); err != nil {
		t.Fatalf("resend with a message pending: %v", err)
	}
	if err := client.Conn.FlushWithContext(flushes); err != nil {
		t.Fatalf("flush after the resend: %v", err)
	}
	if n := sent(from); n != 0 {
		t.Fatalf("the client sent the subscription %d times while a message delivered before the revocation was pending, want 0", n)
	}
	if client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK is true for a revoked subscription the client did not send again")
	}

	close(release)
	waitFor(t, "the client to send the subscription again once the handler took both messages", func() bool {
		if err := client.ResendRefusedCore(); err != nil {
			t.Fatalf("resend: %v", err)
		}
		if err := client.Conn.FlushWithContext(flushes); err != nil {
			t.Fatalf("flush after the resend: %v", err)
		}
		return sent(from) > 0
	})
	if n := sent(from); n != 1 {
		t.Fatalf("the client sent the subscription %d times, want 1", n)
	}
	for range 2 {
		if got := testwait.Receive(t, "the handler to be handed both messages delivered before the revocation", handled); got != topic {
			t.Fatalf("the handler was handed %s, want %s", got, topic)
		}
	}
}

func revokedCoreClient(t *testing.T, subject, queue string) (*bus.Client, *testnats.Server, string, func(from int) int) {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-DV", "-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.SubscribeCore(subject, func(*natsgo.Msg) {}, queue); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, "_INBOX.>")); err != nil {
		t.Fatalf("reload without the grant: %v", err)
	}
	waitFor(t, "CoreSubOK to read the reload's revocation", func() bool { return !client.CoreSubOK(subject) })
	sent := func(from int) int { return strings.Count(server.Log()[from:], "<<- [SUB "+subject+" ") }
	return client, server, granted, sent
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in revokedCoreClient).
func TestCoreSubOKStaysFalseThroughAResendTheServerRefuses(t *testing.T) {
	const sends = 10
	client, server, _, sent := revokedCoreClient(t, "notifications.>", "resend-answer-test")
	from := len(server.Log())
	for attempt := 1; attempt <= sends; attempt++ {
		waitFor(t, "CoreSubOK to read the refusal before the next send", func() bool { return !client.CoreSubOK("notifications.>") })
		if err := client.ResendRefusedCore(); err != nil {
			t.Fatalf("send %d: %v", attempt, err)
		}
		if client.CoreSubOK("notifications.>") {
			t.Fatalf("CoreSubOK read true right after send %d, which the server refuses", attempt)
		}
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if n := sent(from); n != sends {
		t.Fatalf("the server received %d subscriptions, want the %d the client sent", n, sends)
	}
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in revokedCoreClient).
func TestResendRefusedCoreSendsNothingForTheRefusalOfTheSessionBeforeAReconnect(t *testing.T) {
	const subject = "notifications.>"
	client, server, granted, sent := revokedCoreClient(t, subject, "resend-session-test")
	held, release := make(chan struct{}), make(chan struct{})
	var hold, free sync.Once
	let := func() { free.Do(func() { close(release) }) }
	t.Cleanup(let)
	client.AddDisconnectHook(func() {
		hold.Do(func() {
			close(held)
			<-release
		})
	})

	from := len(server.Log())
	server.Restart(t, granted)
	testwait.Receive(t, "the restart's disconnect to reach the hook", held)
	waitFor(t, "the client to reconnect while its reconnect callback waits", func() bool {
		return client.Conn.Status() == natsgo.CONNECTED && client.Conn.Stats().Reconnects == 1
	})
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the reconnected connection: %v", err)
	}
	if client.CoreSubOK(subject) {
		t.Fatal("CoreSubOK reads true before the reconnect callback ran; the test proves nothing about the gap")
	}
	if err := client.ResendRefusedCore(); err != nil {
		t.Fatalf("resend in the gap: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the resend: %v", err)
	}
	subs, unsubs := sent(from), strings.Count(server.Log()[from:], "<<- [UNSUB ")
	let()
	if subs != 1 || unsubs != 0 {
		t.Fatalf("after the reconnect and before its callback ran, the server received %d SUBs and %d UNSUBs; want nats.go's one SUB and no UNSUB", subs, unsubs)
	}
	waitFor(t, "CoreSubOK once the reconnect callback ran", func() bool { return client.CoreSubOK(subject) })
}
