package bus_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	grantedRole = "notifications.role.granted"
	deniedRole  = "notifications.role.denied"
)

// grantedClient connects a bus client, with options (through bus.ConnectLettingRetries, so no
// retry of its constructor waits on the fake of a row passing WithClock, whichever clock holds
// that retry), as a user NATS lets publish only to the granted role topic and to inboxes, and
// returns it with a plain connection of the same user that the tests subscribe through. Both read
// the user's seed from a lookup of the test's own (testnats.SeedOnly), never from the process's
// environment, so a test that calls it can run in parallel.
func grantedClient(t *testing.T, options ...bus.ConnectOption) (*bus.Client, *natsgo.Conn) {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, grantedRole, "_INBOX.>").URL
	environment := testnats.SeedOnly(seed)
	client, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, append([]bus.ConnectOption{bus.WithEnvironment(environment)}, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	subscriber, err := bus.Dial("role-subscriber", []string{uri}, environment)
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

// A core publish the server denies returns the denial, naming the subject, where core NATS itself
// reports nothing to the publisher; a granted one after it is still accepted and delivered, so
// the connection's recorded violation does not fail every later publish. Publish takes the core
// transport for these role lanes (bus.Client.UsesCoreTransport).
//
// Each publish is answered by the server alone: Publish arms its bound (publishBound, 5 s) on the
// client's clock (WithClock), here a fake the row never moves (clocktest.Held), which holds every
// client timer and none of the waits between a connect's tries (those run on the client's dial
// clock, WithDialClock, the real clock here), so the bound never ends either publish however long
// the server takes. The row waits for each publish to return through the shared wait
// (testwait.Returns), which names a publish that does not, and reads no duration.
func TestPublishReportsACorePublishNATSDenies(t *testing.T) {
	t.Parallel()
	client, subscriber := grantedClient(t, bus.WithClock(clocktest.Held()))
	received, err := subscriber.SubscribeSync(grantedRole)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush subscription: %v", err)
	}

	testwait.Returns(t, "the denied publish to return, on a client whose clock the row never moves", func() {
		err = client.Publish(roleEnvelope(deniedRole))
	})
	if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("denied publish returned %v, want ErrPublishDenied wrapping the permissions violation", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+deniedRole+`"`) {
		t.Fatalf("denied publish error %q does not carry the server's violation for %s", err, deniedRole)
	}

	testwait.Returns(t, "the granted publish after the denial to return, on a client whose clock the row never moves", func() {
		err = client.Publish(roleEnvelope(grantedRole))
	})
	if err != nil {
		t.Fatalf("granted publish after a denial returned %v", err)
	}
	if _, err := received.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("granted publish was not delivered: %v", err)
	}
}

// jetStreamGrantedClient connects a stream-owning bus client as a user NATS lets publish only to
// the subjects allow names, beside the JetStream API and the inboxes the client needs to create
// its stream and to be answered on it. The client reads the user's seed from a lookup of the
// test's own (testnats.SeedOnly), never from the process's environment, so a test that calls it
// can run in parallel.
func jetStreamGrantedClient(t *testing.T, allow ...string) *bus.Client {
	t.Helper()
	return jetStreamClientAllowing(t, allow)
}

// jetStreamClientAllowing connects a stream-owning bus client, with options (through
// bus.ConnectLettingRetries, so no retry of its constructor waits on the fake of a row passing
// WithClock, whichever clock holds that retry), as a user NATS lets publish only to the subjects
// allow names, beside the JetStream API and the inboxes the client needs to create its stream and
// to be answered on it: jetStreamGrantedClient's grant, with options of the row's own. The client
// reads the user's seed from a lookup of the test's own (testnats.SeedOnly), so a test that calls
// it can run in parallel.
func jetStreamClientAllowing(t *testing.T, allow []string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyGranted(t, public, append([]string{"$JS.API.>", "_INBOX.>"}, allow...)...).URL
	client, err := bus.ConnectLettingRetries(t, bus.ConnectOwningStream, []string{uri}, append([]bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}, options...)...)
	if err != nil {
		t.Fatalf("connect as the user granted %q: %v", allow, err)
	}
	t.Cleanup(client.Close)
	return client
}

// deniedJetStreamClient connects a stream-owning bus client, with options, as a user NATS lets
// publish only to the JetStream API and to inboxes, the grant jetStreamGrantedClient gives a user
// it names no subject for: every publish to a stream subject is denied.
func deniedJetStreamClient(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return jetStreamClientAllowing(t, nil, options...)
}

// publishRefusalsOf returns a channel that takes the server's refusal of each publish to subject
// that client's connection reports, once the client's own handler of it has returned. That handler
// records the refusal under its subject (onAsyncError), for the publish that earned it to name
// (deniedPublish), so a refusal taken here is one the client has recorded.
func publishRefusalsOf(client *bus.Client, subject string) <-chan error {
	conn := client.Connection()
	refused := make(chan error, 4)
	handled := conn.ErrorHandler()
	conn.SetErrorHandler(func(nc *natsgo.Conn, sub *natsgo.Subscription, err error) {
		handled(nc, sub, err)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Permissions Violation for Publish to "`+subject+`"`) {
			select {
			case refused <- err:
			default:
			}
		}
	})
	return refused
}

// A JetStream publish the server denies returns the denial, naming the subject, rather than an
// unreachable NATS: the stream acknowledges a denied publish with nothing, so a publisher reading
// the acknowledgement alone meets the window running out and reports an outage. A publish of the
// same stream subject under a grant that covers it is accepted and retained.
//
// The denied publish names its denial once its wait for the acknowledgement has ended, at its
// bound (publishBound, 5 s): Publish arms that bound on the client's clock (WithClock), and the
// stored publish under it arms the same bound again on its acknowledgement clock
// (WithPublishAcknowledgementClock), whose deadline is later by the time between the two, so the
// first ends the wait. The row hands both options one clocktest.Fake (which holds every client
// timer, while no retry of the constructor waits on it, whichever clock holds that retry, since
// deniedJetStreamClient connects through bus.ConnectLettingRetries), so neither bound runs on the
// wall clock, and waits until the server's refusal of the publish has reached the client and the
// client's handler has recorded it (publishRefusalsOf), then until both bounds are armed on the
// fake, and moves the fake to them, which ends the wait. Each of those two waits reads the
// publish's answer too (failIfReturned), so a publish that returned before them fails the row at
// once and prints that answer, where a wait for the fact alone would run on until testwait gives
// up near the test binary's deadline. Each wait is the shared one's, and the row reads no duration.
//
// The granted publish is answered by the stream alone: its client hands both options a fake the
// row never moves (clocktest.Held), which holds every client timer and none of the waits between a
// connect's tries (those run on the client's dial clock, WithDialClock, the real clock here), so
// neither arm of its bound ends it however long the stream takes, and the row waits for it to
// return through the shared wait (testwait.Returns), which names a publish that does not. The
// row's read of the retained copy (GetLastMsg) goes through the client's JetStream context, which
// keeps the bus's request wait (10 s), since each of the client's requests must be answered and a
// shorter wait would end a request the row needs answered.
func TestPublishReportsAJetStreamPublishNATSDenies(t *testing.T) {
	t.Parallel()
	const topic = "notifications.dispatch.issue.ACME-1.message.created"
	envelope := contracts.Envelope{
		EventID:       "evt-jetstream-denied",
		Source:        "dispatch",
		SourceEventID: "source-jetstream-denied",
		Topic:         topic,
		DedupeKey:     "publish.jetstream.denied",
		IssuedAt:      contracts.NowMillis(),
	}

	start := time.Now()
	fake := clocktest.New(start)
	denied := deniedJetStreamClient(t, bus.WithClock(fake), bus.WithPublishAcknowledgementClock(fake))
	refused := publishRefusalsOf(denied, topic)
	answered := make(chan error, 1)
	go func() { answered <- denied.Publish(envelope) }()
	testwait.Until(t, "control: the server's refusal of the denied publish, recorded by the client", func() (struct{}, bool) {
		failIfReturned(t, "the denied publish", "the client recorded the server's refusal of it", answered)
		select {
		case <-refused:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	end := start.Add(bus.PublishBound)
	testwait.Until(t, "the denied publish's bound to be armed on the client's clock and on its acknowledgement clock (the last read is the deadlines armed on the fake)", func() ([]time.Time, bool) {
		failIfReturned(t, "the denied publish", "its bound was armed on both clocks", answered)
		armed := fake.Armed()
		atEnd := 0
		for _, at := range armed {
			if at.Equal(end) {
				atEnd++
			}
		}
		return armed, atEnd >= 2
	})
	fake.Set(end)
	err := testwait.Receive(t, "the denied publish to answer once its bound ended", answered)
	if !errors.Is(err, bus.ErrPublishDenied) || !errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Fatalf("denied JetStream publish returned %v, want ErrPublishDenied wrapping the permissions violation", err)
	}
	if errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("denied JetStream publish returned %v, which reads as an unreachable NATS", err)
	}
	if !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+topic+`"`) {
		t.Fatalf("denied JetStream publish error %q does not carry the server's violation for %s", err, topic)
	}

	held := clocktest.Held()
	granted := jetStreamClientAllowing(t, []string{"notifications.dispatch.>"}, bus.WithClock(held), bus.WithPublishAcknowledgementClock(held))
	testwait.Returns(t, "the granted JetStream publish to return, on a client whose clocks the row never moves", func() {
		err = granted.Publish(envelope)
	})
	if err != nil {
		t.Fatalf("granted JetStream publish returned %v", err)
	}
	if _, err := granted.JS().GetLastMsg(bus.Stream, topic); err != nil {
		t.Fatalf("the stream did not retain the granted publish: %v", err)
	}
}

// beyondTheWaits is a span for a bound of the product's that a row must see a call answer before:
// counted from now, it ends after every wait of t has given up, at the test binary's deadline,
// which those waits give up ahead of (testwait.GiveUpAt), or, under -timeout 0, where no wait gives
// up, as far off as a time.Duration reaches. A call that waits such a bound out has not returned
// when the row's wait for it gives up, which fails the row naming that wait; so a call that
// returned did so before its bound ended, which the row reads from the order of the two and not
// from a clock, and a loaded machine only makes the answer come later.
func beyondTheWaits(t *testing.T) time.Duration {
	if deadline, bounded := t.Deadline(); bounded {
		return time.Until(deadline)
	}
	return math.MaxInt64
}

// A role-lane forward the server denies returns the denial at once, before any wait: the listener
// reports it delivery_failed rather than holding the role send open for its whole window. The
// forward's window here ends only after every wait of the row has given up (beyondTheWaits), so a
// forward that waited its window out would still be waiting when the row's wait for its return
// (testwait.Returns) gives up, which fails the row naming that wait: a return is a return before
// the window ended.
func TestStartRequestStoredToReportsAForwardNATSDenies(t *testing.T) {
	t.Parallel()
	client, _ := grantedClient(t)
	window := beyondTheWaits(t)
	var err error
	testwait.Returns(t, "the denied forward to return, which one that waits out its window does only after this wait has given up", func() {
		_, err = client.StartRequestStoredTo(deniedRole, roleEnvelope(deniedRole), bus.ForwardMsgID("denied-forward", deniedRole), window)
	})
	if !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("denied forward returned %v, want ErrPublishDenied", err)
	}
}

// A window's Request the server denies answers the denial at once, not as a Request nobody
// answered. The Request's timeout runs on a fake clock the row never moves
// (WithPublishAcknowledgementClock), so it never fires, and only the denial can answer the Request:
// a Request that waited for its timeout instead would wait until the shared wait gives up, which
// fails the row naming the answer it waited for.
func TestAWindowRequestReportsAForwardNATSDenies(t *testing.T) {
	t.Parallel()
	client, _ := grantedClient(t, bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())))
	// The timeout's timer, on the fake, never fires here; it still bounds the Request's flush, on
	// the wall clock.
	answered := client.WindowUntil(nil).Request(deniedRole, roleEnvelope(deniedRole), bus.RequestOptions{MsgID: bus.ForwardMsgID("denied", deniedRole), Timeout: 2 * time.Second})
	if err := testwait.Receive(t, "the denied Request to be answered, which its timeout never does here", answered); !errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("denied Request answered %v, want ErrPublishDenied", err)
	}
}

// The connection probe's request (RequestCore) the server denies answers the denial at once, not
// as a subject that kept silent until the deadline: the send route counts the session connected
// and logs the denial (cmd/listener), and a probe that waited would spend the send's budget. The
// request's deadline here ends only after every wait of the row has given up (beyondTheWaits), so a
// probe that waited its deadline out would still be waiting when the row's wait for its return
// (testwait.Returns) gives up, which fails the row naming that wait: a return is a return before
// the deadline ended.
func TestARequestCoreNATSDeniesAnswersTheDenialAtOnce(t *testing.T) {
	t.Parallel()
	client, _ := grantedClient(t)
	// The bound under test, not a wait: a denial answers at once, and a probe that waits for an
	// answer instead runs out this deadline, which comes only after the row's wait has given up.
	ctx, cancel := context.WithTimeout(t.Context(), beyondTheWaits(t))
	defer cancel()
	var err error
	testwait.Returns(t, "the denied request to return, which one that waits out its deadline does only after this wait has given up", func() {
		_, err = client.RequestCore(ctx, deniedRole, natsgo.NewInbox(), natsgo.Header{"Envoy-Probe": []string{"1"}})
	})
	if !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("denied request answered %v, want ErrPublishDenied", err)
	}
}

// The server's refusal of the core subscription the client sent again on reconnecting reads as an
// inactive subscription until a server that grants it accepts it again. nats.go keeps a refused
// subscription valid and only records the refusal, so the listener's role lane, reconnected onto
// a server restarted without its grant on notifications.role.>, would deliver nothing while its
// /healthz answered healthy and subscribed. CoreSubOK is what that check reads
// (cmd/listener/main.go, "role lane subscription inactive"). The client redials shortReconnectWait
// apart (WithReconnectWait), so it reconnects to each restarted server as soon as nats.go dials it,
// and the row waits for each reconnect's effect, reading no duration.
func TestCoreSubOKIsFalseWhileTheServerRefusesTheResentSubscription(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "refusal-test"
		topic   = "notifications.team.refusal-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	environment := testnats.SeedOnly(seed)
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(environment), bus.WithReconnectWait(shortReconnectWait))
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
	// The flush returns once the server has handled every protocol line the client sent before it,
	// the re-sent subscription among them.
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the re-sent subscription: %v", err)
	}
	publisher, err := bus.Dial("refusal-publisher", []string{uri}, environment)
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

// A reload that takes the grant away revokes the core subscription the server had accepted, and
// the server says so in a refusal of its own form (`Permissions Violation for Subscription to
// "<subject>" (sid "<sid>")`), naming no queue group: CoreSubOK reads it as refused while the
// connection stays up, though nats.go keeps the subscription valid and leaves the refusal of a
// queue subscription unrecorded. A restart onto a configuration that grants it again, to which the
// client re-sends the subscription, makes it OK again. The client redials shortReconnectWait apart
// (WithReconnectWait), so it reconnects to the restarted server as soon as nats.go dials it, and
// the row waits for that reconnect's effect, reading no duration.
func TestCoreSubOKIsFalseOnceAReloadRevokesTheSubscription(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "revocation-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReconnectWait(shortReconnectWait))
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
	// The server's own wording for the refusal has changed between versions (v2.15.1 names the
	// queue group between the subject and the sid), so what this asserts is the refusal and the
	// subject it names, not the sentence.
	if err := client.Conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) ||
		!strings.Contains(err.Error(), `Permissions Violation for Subscription to "`+subject+`"`) {
		t.Fatalf("the server's last error is %v, want its revocation of %s", err, subject)
	}

	server.Restart(t, granted)
	waitFor(t, "CoreSubOK once a restarted server that grants the subscription has it again", func() bool {
		return client.Connected() && client.CoreSubOK()
	})
}

// ResendRefusedCore sends a revoked core subscription again only once the handler has taken every
// message the server delivered to it before the revocation: the unsubscribe that follows the send
// would drop them. While the handler holds the first message and the second waits behind it, it
// sends nothing; once the handler has taken both, it sends one SUB, and the handler was handed
// both messages.
func TestResendRefusedCoreWaitsForTheMessagesTheRevokedSubscriptionHolds(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.>"
		queue   = "resend-test"
		topic   = "notifications.team.resend-test"
	)
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-DV", "-js"}, false)
	environment := testnats.SeedOnly(seed)
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(environment))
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
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	publisher, err := bus.Dial("resend-publisher", []string{uri}, environment)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	for range 2 {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
	testwait.Receive(t, "the handler to be handed a message", entered)
	// The server queued both deliveries before the PONG this flush waits for, so the second one
	// is in the subscription's pending messages once it returns.
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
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
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the resend: %v", err)
	}
	if n := sent(from); n != 0 {
		t.Fatalf("the client sent the subscription %d times while a message delivered before the revocation was pending, want 0", n)
	}
	if client.CoreSubOK() {
		t.Fatal("CoreSubOK is true for a revoked subscription the client did not send again")
	}

	close(release)
	// One context for every flush of the wait below, rather than a context and its cleanup on each
	// of its passes.
	flushing := testnats.Context(t)
	waitFor(t, "the client to send the subscription again once the handler took both messages", func() bool {
		if err := client.ResendRefusedCore(); err != nil {
			t.Fatalf("resend: %v", err)
		}
		if err := client.Conn.FlushWithContext(flushing); err != nil {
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

// revokedCoreClient connects a client, with options (through bus.ConnectLettingRetries, so no
// retry of its constructor waits on the fake of a row passing WithClock, whichever clock holds
// that retry), as a user the server first grants subject, subscribes it in queue, and then has the
// server reload without the grant, which revokes the subscription. It returns the client, the
// server, its granting configuration and a count of the subscriptions to subject the server
// received after a point in its log. The client reads the user's seed from a lookup of the test's
// own (testnats.SeedOnly), never from the process's environment, so a test that calls it can run
// in parallel.
func revokedCoreClient(t *testing.T, subject, queue string, options ...bus.ConnectOption) (*bus.Client, *testnats.Server, string, func(from int) int) {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.SubscribeGrantConfig(public, subject, "_INBOX.>")
	server, uri := testnats.StartConfig(t, granted, []string{"-DV", "-js"}, false)
	client, err := bus.ConnectLettingRetries(t, bus.Connect, []string{uri}, append([]bus.ConnectOption{bus.WithEnvironment(testnats.SeedOnly(seed))}, options...)...)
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

// ResendRefusedCore keeps the refusal mark until the server has answered what it sent: right after
// a send the server refuses, CoreSubOK still reads false. Cleared before the answer, it read true
// for about one round trip after each send, and /healthz answered 200 for a lane the server
// refuses. Each of the ten sends here is counted in the server's trace, so a pass is not a send
// that never happened.
func TestCoreSubOKStaysFalseThroughAResendTheServerRefuses(t *testing.T) {
	t.Parallel()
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

// A refusal of the session before a reconnect is not answered. Once nats.go has reconnected, it has
// sent the subscription again to the new server, but the mark it set on the old session stays until
// the reconnect callback clears it (onReconnect). A send in that gap sent a second SUB and
// unsubscribed the one the new server had just accepted. Here a disconnect hook holds nats.go's
// callback goroutine, so the reconnect callback waits while the client is connected to the
// restarted server, which grants the subscription: ResendRefusedCore sends nothing, and the server
// receives nats.go's SUB alone and no UNSUB. The client redials shortReconnectWait apart
// (WithReconnectWait), so it reconnects to the restarted server as soon as nats.go dials it; the
// row waits for nats.go to read the connection connected with a reconnect counted, and reads no
// duration. nats.go counts a reconnect for each dial the relay of the stopped server accepts and
// closes, so the count may pass one; only the dial that reached the restarted server sent the
// subscription again.
func TestResendRefusedCoreSendsNothingForTheRefusalOfTheSessionBeforeAReconnect(t *testing.T) {
	t.Parallel()
	const subject = "notifications.>"
	client, server, granted, sent := revokedCoreClient(t, subject, "resend-session-test", bus.WithReconnectWait(shortReconnectWait))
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
		return client.Conn.Status() == natsgo.CONNECTED && client.Conn.Stats().Reconnects > 0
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
