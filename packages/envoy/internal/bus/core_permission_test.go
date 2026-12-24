package bus_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestPublishReportsACorePublishNATSDenies(t *testing.T) {
	client, subscriber := grantedClient(t)
	received, err := subscriber.SubscribeSync(grantedRole)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}

	err = client.Publish(roleEnvelope(deniedRole))
	if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("denied publish returned %v, want ErrPublishDenied wrapping the permissions violation", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+deniedRole+`"`) {
		t.Fatalf("denied publish error %q does not carry the server's violation for %s", err, deniedRole)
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
	_, err := client.StartRequestStoredTo(deniedRole, roleEnvelope(deniedRole), bus.ForwardMsgID("denied-forward", deniedRole), 2*time.Second, bus.Keep{})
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

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestARequestCoreNATSDeniesAnswersTheDenialAtOnce(t *testing.T) {
	client, _ := grantedClient(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	started := time.Now()
	_, err := client.RequestCore(ctx, deniedRole, natsgo.NewInbox(), natsgo.Header{"Envoy-Probe": []string{"1"}})
	if !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("denied request answered %v, want ErrPublishDenied", err)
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
	if !client.CoreSubOK() {
		t.Fatal("CoreSubOK is false on a server that grants the subscription")
	}

	server.Restart(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"))
	waitFor(t, "CoreSubOK to read the restarted server's refusal of the re-sent subscription", func() bool {
		return client.Connected() && !client.CoreSubOK()
	})
	if !held.IsValid() {
		t.Fatal("nats.go dropped the refused subscription; the test proves nothing about a refusal it keeps valid")
	}
	if err := client.Conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("the restarted server's last error is %v, want its refusal of %s", err, subject)
	}

	server.Restart(t, granted)
	waitFor(t, "CoreSubOK once a server that grants the subscription has it again", func() bool {
		return client.Connected() && client.CoreSubOK()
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
	if !client.CoreSubOK() {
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
	if !client.CoreSubOK() {
		t.Fatal("CoreSubOK is false on a server that grants the subscription")
	}

	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, "_INBOX.>")); err != nil {
		t.Fatalf("reload without the grant: %v", err)
	}
	waitFor(t, "CoreSubOK to read the reload's revocation of the subscription", func() bool {
		return !client.CoreSubOK()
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
		return client.Connected() && client.CoreSubOK()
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
	waitFor(t, "CoreSubOK to read the reload's revocation", func() bool { return !client.CoreSubOK() })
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
	if client.CoreSubOK() {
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
	waitFor(t, "CoreSubOK to read the reload's revocation", func() bool { return !client.CoreSubOK() })
	sent := func(from int) int { return strings.Count(server.Log()[from:], "<<- [SUB "+subject+" ") }
	return client, server, granted, sent
}

//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in revokedCoreClient).
func TestCoreSubOKStaysFalseThroughAResendTheServerRefuses(t *testing.T) {
	const sends = 10
	client, server, _, sent := revokedCoreClient(t, "notifications.>", "resend-answer-test")
	from := len(server.Log())
	for attempt := 1; attempt <= sends; attempt++ {
		waitFor(t, "CoreSubOK to read the refusal before the next send", func() bool { return !client.CoreSubOK() })
		if err := client.ResendRefusedCore(); err != nil {
			t.Fatalf("send %d: %v", attempt, err)
		}
		if client.CoreSubOK() {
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
	if client.CoreSubOK() {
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
	waitFor(t, "CoreSubOK once the reconnect callback ran", client.CoreSubOK)
}

// A core subscription reads refused (CoreSubRefused true, CoreSubOK false) from its first send until
// the server confirms it, and from the server's refusal until the server confirms a send of it
// again; a reconnect alone confirms nothing. Each reading is taken where the server cannot have
// answered yet: the first send's while the proxy holds the server's replies, and each reconnect's
// while the client's confirmation waits before its flush. A reconnect whose resend the server
// refuses before the client confirms it leaves the subscription refused. A reconnect under a grant
// that holds it again confirms nats.go's own resend: the server receives the subscription once. A
// connection cut under a subscription the server granted never reads refused.
func TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt(t *testing.T) {
	t.Parallel()
	const refusedSubject, grantedSubject = "notifications.team.confirm-refused", "notifications.team.confirm-granted"
	seed, public := testnats.User(t)
	server, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, grantedSubject, "_INBOX.>"), []string{"-DV", "-js"}, false)
	proxy := testnats.StartProxy(t, uri)
	connect := func(beforeFlush *atomic.Pointer[func()]) *bus.Client {
		t.Helper()
		client, err := bus.Connect([]string{proxy.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReconnectWait(10*time.Millisecond),
			bus.WithBeforeCoreSendFlush(func() {
				if hook := beforeFlush.Load(); hook != nil {
					(*hook)()
				}
			}))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		return client
	}

	var refusedFlush atomic.Pointer[func()]
	refused := connect(&refusedFlush)
	firstSend := make(chan bool, 1)
	first := func() {
		firstSend <- refused.CoreSubRefused()
		proxy.Restore()
	}
	refusedFlush.Store(&first)
	proxy.FreezeServerReplies()
	if _, err := refused.SubscribeCore(refusedSubject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("subscribe %s: %v", refusedSubject, err)
	}
	var read bool
	select {
	case read = <-firstSend:
	default:
		read = refused.CoreSubRefused()
		proxy.Restore()
	}
	if !read {
		t.Fatal("CoreSubRefused read false after the first send and before the server answered it, want true until the server confirms it")
	}
	if !refused.CoreSubRefused() || refused.CoreSubOK() {
		t.Fatalf("after the server refused the first send CoreSubRefused = %t and CoreSubOK = %t, want true and false", refused.CoreSubRefused(), refused.CoreSubOK())
	}
	refusedHooks := make(chan struct{}, 1)
	refused.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case refusedHooks <- struct{}{}:
		default:
		}
		return nil
	})

	entered, proceed := make(chan struct{}, 1), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(goOn)
	stillRefused := func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-proceed
	}
	refusedFlush.Store(&stillRefused)
	proxy.Cut()
	waitFor(t, "the refused client to see the cut", func() bool { return !refused.Connected() })
	proxy.Restore()
	confirming := false
	testwait.Until(t, "the refused client's reconnect to reach its confirmation or its reconnect hooks", func() (struct{}, bool) {
		select {
		case <-entered:
			confirming = true
			return struct{}{}, true
		case <-refusedHooks:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	if confirming {
		testwait.Until(t, "the server's refusal of nats.go's resend to reach the reconnected connection", func() (string, bool) {
			err := refused.Connection().LastError()
			return fmt.Sprint(err), errors.Is(err, natsgo.ErrPermissionViolation)
		})
		goOn()
		testwait.Receive(t, "the refused client's reconnect hooks", refusedHooks)
	}
	if !refused.CoreSubRefused() || refused.CoreSubOK() {
		t.Fatalf("after a reconnect whose resend the server refused before the client confirmed it CoreSubRefused = %t and CoreSubOK = %t, want true and false", refused.CoreSubRefused(), refused.CoreSubOK())
	}

	if err := server.Reload(t, testnats.SubscribeGrantConfig(public, grantedSubject, refusedSubject, "_INBOX.>")); err != nil {
		t.Fatalf("regrant %s: %v", refusedSubject, err)
	}
	var grantedFlush atomic.Pointer[func()]
	granted := connect(&grantedFlush)
	if _, err := granted.SubscribeCore(grantedSubject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("subscribe %s: %v", grantedSubject, err)
	}
	if granted.CoreSubRefused() || !granted.CoreSubOK() {
		t.Fatalf("after the server granted the first send CoreSubRefused = %t and CoreSubOK = %t, want false and true", granted.CoreSubRefused(), granted.CoreSubOK())
	}
	var readingsMu sync.Mutex
	var readings []bool
	record := func() {
		readingsMu.Lock()
		defer readingsMu.Unlock()
		readings = append(readings, granted.CoreSubRefused())
	}
	granted.AddDisconnectHook(record)
	granted.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		record()
		return nil
	})

	reached, released := make(chan bool, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	resend := func() {
		reached <- refused.CoreSubRefused()
		<-released
	}
	refusedFlush.Store(&resend)
	from := len(server.Log())
	proxy.Cut()
	waitFor(t, "both clients to see the cut", func() bool { return !refused.Connected() && !granted.Connected() })
	proxy.Restore()
	var between bool
	testwait.Until(t, "the refused client's reconnect to reach its send or its reconnect hooks", func() (struct{}, bool) {
		select {
		case between = <-reached:
			between = between && refused.CoreSubRefused() && !refused.CoreSubOK()
			return struct{}{}, true
		case <-refusedHooks:
			between = refused.CoreSubRefused()
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	if !between {
		t.Fatal("between the reconnect and the server's confirmation of the regranted subscription CoreSubRefused read false, want true")
	}
	release()
	waitFor(t, "the server's confirmation of the regranted subscription", func() bool { return !refused.CoreSubRefused() && refused.CoreSubOK() })
	if sent := strings.Count(server.Log()[from:], "<<- [SUB "+refusedSubject+" "); sent != 1 {
		t.Fatalf("the server received the regranted subscription %d times after the cut, want nats.go's resend alone", sent)
	}

	waitFor(t, "the granted client's disconnect and reconnect hooks", func() bool {
		readingsMu.Lock()
		defer readingsMu.Unlock()
		return len(readings) >= 2
	})
	readingsMu.Lock()
	taken := slices.Clone(readings)
	readingsMu.Unlock()
	if slices.Contains(taken, true) || granted.CoreSubRefused() || !granted.CoreSubOK() {
		t.Fatalf("across a cut under a granted subscription CoreSubRefused read %v and then %t with CoreSubOK %t, want never refused", taken, granted.CoreSubRefused(), granted.CoreSubOK())
	}
}
