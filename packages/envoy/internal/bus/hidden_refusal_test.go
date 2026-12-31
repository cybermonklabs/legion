//go:build testhooks

package bus

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenSubject  = "hidden.asked"
	hidingSubject  = "hidden.other"
	hiddenSubQueue = "hidden-queue"
)

func refusingGrant(deniedSubscriptions ...string) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{hiddenSubject, hidingSubject}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}, Deny: deniedSubscriptions},
	}
}

func connectRefused(t *testing.T, grant testnats.Grant, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{testnats.StartGrantedAnonymously(t, grant).URL()}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func holdErrors(t *testing.T, conn *nats.Conn) (release func(), handled <-chan error) {
	t.Helper()
	handle, gate, passed := conn.ErrorHandler(), make(chan struct{}), make(chan error, 16)
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		<-gate
		handle(nc, sub, err)
		passed <- err
	})
	return release, passed
}

type connStep func(t *testing.T, conn *nats.Conn)

func refusedPublish(t *testing.T, conn *nats.Conn) {
	t.Helper()
	drawRefusal(t, conn, hidingSubject)
}

func slowConsumer(t *testing.T, conn *nats.Conn) {
	t.Helper()
	subject := conn.NewInbox()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the slow consumer: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("limit the slow consumer: %v", err)
	}
	for range 3 {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("publish past the slow consumer's limit: %v", err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush past the slow consumer's limit: %v", err)
	}
	if last := conn.LastError(); !errors.Is(last, nats.ErrSlowConsumer) {
		t.Fatalf("the connection's last error is %v, want the slow consumer's", last)
	}
}

func brokenHeaders(t *testing.T, conn *nats.Conn) {
	t.Helper()
	subject := conn.NewInbox()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to the message with broken headers: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to the message with broken headers: %v", err)
	}
	testnats.PublishHeaderBlock(t, conn.ConnectedUrl(), "", subject, []byte("BROKEN\r\n\r\n"), nil)
	if _, err := sub.NextMsgWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("read the message with broken headers: %v", err)
	}
	if last := conn.LastError(); !errors.Is(last, nats.ErrBadHeaderMsg) {
		t.Fatalf("the connection's last error is %v, want the broken headers'", last)
	}
}

func anotherSubscription(t *testing.T, conn *nats.Conn) {
	t.Helper()
	if _, err := conn.SubscribeSync(conn.NewInbox()); err != nil {
		t.Fatalf("subscribe beside the subscription: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription beside: %v", err)
	}
}

func behindTheAnswer(t *testing.T, conn *nats.Conn, steps []connStep) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	for _, step := range steps {
		step(t, conn)
	}
}

func subscribeBefore(t *testing.T, client *Client, conn *nats.Conn, steps []connStep) <-chan error {
	t.Helper()
	ctx, current := testwait.Context(t), client.Connection()
	subscribed, stepped, answered := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	defer close(stepped)
	go func() {
		_, err := client.SubscribeAccepted(ctx, func() *nats.Conn { return current }, hiddenSubject, func() (*nats.Subscription, error) {
			current = conn
			sub, err := conn.SubscribeSync(hiddenSubject)
			close(subscribed)
			<-stepped
			return sub, err
		})
		answered <- err
	}()
	testwait.Receive(t, "the client to send the subscription", subscribed)
	behindTheAnswer(t, conn, steps)
	return answered
}

func sendCoreOnce(t *testing.T, client *Client, registration recoverableSubscription, reconnects uint64) (sub *nats.Subscription, refusal, err error) {
	t.Helper()
	heard := client.heard.watch(client.Conn)
	defer heard.stop()
	return client.sendCore(registration, heard, client.js, reconnects)
}

func TestASubscriptionBesideOtherErrorsIsJudgedByItsOwnRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		refused        bool
		before, behind []connStep
	}{
		{name: "refused before another refusal", refused: true, behind: []connStep{refusedPublish}},
		{name: "granted before another refusal", behind: []connStep{refusedPublish}},
		{name: "refused between two slow consumers and before another refusal", refused: true, before: []connStep{slowConsumer}, behind: []connStep{slowConsumer, refusedPublish}},
		{name: "refused before a slow consumer", refused: true, behind: []connStep{slowConsumer}},
		{name: "granted before a slow consumer", behind: []connStep{slowConsumer}},
		{name: "granted between two slow consumers", before: []connStep{slowConsumer}, behind: []connStep{slowConsumer}},
		{name: "refused before a message with broken headers", refused: true, behind: []connStep{brokenHeaders}},
		{name: "granted before a message with broken headers", behind: []connStep{brokenHeaders}},
	} {
		grant := refusingGrant()
		if row.refused {
			grant = refusingGrant(hiddenSubject)
		}
		t.Run("SubscribeAccepted "+row.name, func(t *testing.T) {
			t.Parallel()
			client := connectRefused(t, grant)
			conn := client.Connection()
			for _, step := range row.before {
				step(t, conn)
			}
			err := testwait.Receive(t, "the answer to the subscription", subscribeBefore(t, client, conn, row.behind))
			if row.refused != errors.Is(err, ErrSubscriptionRefused) || !row.refused && err != nil {
				t.Fatalf("the subscription = %v, want refused %t", err, row.refused)
			}
		})
		t.Run("a core send "+row.name, func(t *testing.T) {
			t.Parallel()
			var client *Client
			client = connectRefused(t, grant, clientOption(func(o *connectOpts) {
				o.beforeCoreSendFlush = func() { behindTheAnswer(t, client.Conn, row.behind) }
			}))
			for _, step := range row.before {
				step(t, client.Conn)
			}
			registration := recoverableSubscription{transport: coreSubscription, subject: hiddenSubject, queue: hiddenSubQueue, handler: func(*nats.Msg) {}}
			_, refusal, err := sendCoreOnce(t, client, registration, reconnectsOf(client.Conn))
			if err != nil || (refusal != nil) != row.refused {
				t.Fatalf("the core subscription: accepted %t, %v, want refused %t", refusal == nil, err, row.refused)
			}
		})
	}
}

func TestASubscriptionWaitsUntilTheErrorThatHidesItsRefusalIsHandled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hiding connStep
	}{
		{name: "another refusal", hiding: refusedPublish},
		{name: "a slow consumer", hiding: slowConsumer},
		{name: "a message with broken headers", hiding: brokenHeaders},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := connectRefused(t, refusingGrant(hiddenSubject))
			conn := client.Connection()
			release, _ := holdErrors(t, conn)
			answered := subscribeBefore(t, client, conn, []connStep{row.hiding})
			testwait.Quiet(t, "an answer to the refused subscription before the client has handled its refusal", answered, 500*time.Millisecond,
				"the client has handled neither the refusal nor the error that hides it")
			release()
			if err := testwait.Receive(t, "the answer to the subscription", answered); !errors.Is(err, ErrSubscriptionRefused) {
				t.Fatalf("an answer to the refused subscription once the client has handled its refusal = %v, want %v", err, ErrSubscriptionRefused)
			}
		})
	}
}

func TestASubscriptionBesideTheConnectionsLimitIsNotAccepted(t *testing.T) {
	t.Parallel()
	const limit = 8
	for _, row := range []struct {
		name   string
		free   int
		behind []connStep
	}{
		{name: "it is over the limit"},
		{name: "another one is over the limit", free: 1, behind: []connStep{anotherSubscription}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.StartConfig(t, fmt.Sprintf("max_subscriptions: %d\n", limit), nil, true)
			client, err := Connect([]string{uri})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			for conn.NumSubscriptions() < limit-row.free {
				anotherSubscription(t, conn)
			}
			if last := conn.LastError(); last != nil {
				t.Fatalf("the connection's last error is %v before the subscription, want none", last)
			}
			err = testwait.Receive(t, "the answer to the subscription", subscribeBefore(t, client, conn, row.behind))
			if !errors.Is(err, nats.ErrMaxSubscriptionsExceeded) || errors.Is(err, ErrSubscriptionRefused) {
				t.Fatalf("the subscription = %v, want %v and not %v", err, nats.ErrMaxSubscriptionsExceeded, ErrSubscriptionRefused)
			}
		})
	}
}

func TestAResentCoreSubscriptionKeepsTheMarkOfARefusalHandledAfterItsJudgement(t *testing.T) {
	t.Parallel()
	var client *Client
	sent, stepped, judging := make(chan struct{}), make(chan struct{}), make(chan struct{})
	client = connectRefused(t, refusingGrant(hiddenSubject), clientOption(func(o *connectOpts) {
		o.beforeCoreSendFlush = func() {
			close(sent)
			<-stepped
		}
		o.afterCoreSendFlush = func() {
			if t.Failed() {
				return
			}
			client.subscriptionsMu.Lock()
			close(judging)
		}
	}))
	conn := client.Connection()
	if _, err := client.SubscribeCore(hiddenSubject, func(*nats.Msg) {}, hiddenSubQueue); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	testwait.Eventually(t, "the client to mark the refused core subscription", func() bool { return !client.CoreSubOK(hiddenSubject) })
	slowConsumer(t, conn)
	release, handled := holdErrors(t, conn)

	ids, resent := make(chan uint64, 1), make(chan error, 1)
	go func() {
		ids <- goroutinetest.ID()
		resent <- client.ResendRefusedCore()
	}()
	resending := testwait.Receive(t, "the resend to start", ids)
	testwait.Receive(t, "the resend to send the subscription", sent)
	func() {
		defer close(stepped)
		behindTheAnswer(t, conn, []connStep{slowConsumer})
	}()
	testwait.Receive(t, "the resend to begin its judgement", judging)
	settle := sync.OnceFunc(client.subscriptionsMu.Unlock)
	t.Cleanup(settle)
	testwait.Until(t, "the resend to wait for the subscriptions' lock behind its judgement", func() (string, bool) {
		trace, _ := goroutinetest.Trace(resending)
		state, _, _ := strings.Cut(trace, "\n")
		return trace, strings.Contains(state, "[sync.") && strings.Contains(trace, ".(*Client).ResendRefusedCore(") && !strings.Contains(trace, ".(*Client).sendCore(")
	})
	release()
	testwait.Eventually(t, "the refusal's callback to wait for the subscriptions' lock with the client's lock held", func() bool {
		if client.mu.TryLock() {
			client.mu.Unlock()
			return false
		}
		return true
	})
	settle()
	if err := testwait.Receive(t, "the resend to end", resent); err != nil {
		t.Fatalf("send the core subscription again: %v", err)
	}
	if _, refused := readSubscriptionRefusal(testwait.Receive(t, "the client to handle the refusal of the resent subscription", handled)); !refused {
		t.Fatal("the first error that the client handled after the resend is not the refusal of the subscription")
	}
	if client.CoreSubOK(hiddenSubject) {
		t.Fatal("CoreSubOK reads true for a core subscription that the server refused: the resend cleared the mark of a refusal handled after its judgement, so nothing sends the subscription again")
	}
}

func TestASubscriptionOnAReplacedConnectionIsJudgedByTheNewOnesErrors(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		deny   []string
		behind []connStep
		wants  error
	}{
		{name: "refused", deny: []string{hiddenSubject}, behind: []connStep{refusedPublish}, wants: ErrSubscriptionRefused},
		{name: "granted after a server that refused the login"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			_, other := testnats.User(t)
			refusingTheLogin := testnats.StartGranted(t, testnats.GrantedUser{Public: other, Grant: refusingGrant()})
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refusingGrant(row.deny...)})
			replacing, err := Connect([]string{refusingTheLogin.URL(), server.URL()}, WithEnvironment(testnats.SeedOnly(seed)))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(replacing.Close)
			conn := replacing.Connection()
			if conn.LastError() == nil {
				t.Fatal("the connection keeps no error of the server that refused its login")
			}
			client := connectRefused(t, refusingGrant())
			conn.SetErrorHandler(func(nc *nats.Conn, _ *nats.Subscription, err error) { client.onAsyncError(nc, err) })
			err = testwait.Receive(t, "the answer to the subscription", subscribeBefore(t, client, conn, row.behind))
			if !errors.Is(err, row.wants) {
				t.Fatalf("the subscription on the new connection = %v, want %v", err, row.wants)
			}
		})
	}
}

func TestAReadOfTheStreamsSubjectsIsNotRefusedByAnOlderRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{
		{name: "handled before the read"},
		{name: "handled during the read", held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startRefusedStoredPublisher(t, streamInfoSubject)
			conn := p.client.Connection()
			if p.client.readDeployedSubjects(t.Context(), conn, streamSubjectsRead) || !p.client.subjectsRefused.Swap(false) {
				t.Fatalf("the read under a grant without %s is not refused", streamInfoSubject)
			}
			var older *heldRefusal
			if row.held {
				older = holdRefusal(t, conn, streamInfoSubject)
			}
			p.server.Regrant(t, testnats.GrantedUser{Public: p.public, Grant: refusingGrant()})
			held, read := p.hold.Hold(streamInfoSubject), make(chan bool, 1)
			go func() { read <- p.client.readDeployedSubjects(t.Context(), conn, firstStreamSubjectsRead) }()
			testwait.Receive(t, "the hold to withhold the stream's information", held.Withheld())
			if older != nil {
				older.handle(t)
			}
			if !testwait.Receive(t, "the read to end at its bound", read) || p.client.subjectsRefused.Load() {
				t.Fatal("the read that NATS granted counts as refused: the older refusal answered it")
			}
		})
	}
}

func TestOnlyASubscriptionsWatchKeepsTheErrorsItHears(t *testing.T) {
	t.Parallel()
	var heard heardErrors
	watch, place := heard.watch(&nats.Conn{}), heard.place(&nats.Conn{})
	heard.hear(&nats.Conn{}, nats.ErrSlowConsumer)
	if len(watch.heard) != 1 || len(place.heard) != 0 {
		t.Fatalf("of one error, a subscription's watch keeps %d and a publish's place keeps %d, want 1 and 0", len(watch.heard), len(place.heard))
	}
}

func TestADiscardedConnectionIsForgottenOnceItIsClosed(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "jetstream {}\n", []string{"-js"}, true)
	client, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	discarded := testnats.Connect(t, uri)
	keeps := func() (errors, report bool) {
		client.heard.mu.Lock()
		_, errors = client.heard.handled[discarded]
		client.heard.mu.Unlock()
		client.connFlagMu.Lock()
		defer client.connFlagMu.Unlock()
		_, report = client.connReports[discarded]
		return errors, report
	}
	client.noteConnection(discarded, true)
	client.heard.hear(discarded, nats.ErrPermissionViolation)
	if errors, report := keeps(); !errors || !report {
		t.Fatalf("the client keeps the errors of a connection that it heard: %t, its report: %t, want both", errors, report)
	}
	client.discard(discarded)
	testwait.Eventually(t, "the client to forget the discarded connection's errors", func() bool { errors, _ := keeps(); return !errors })
	testwait.Eventually(t, "the client to forget the discarded connection's report", func() bool { _, report := keeps(); return !report })
}

type storedPublisher struct {
	client  *Client
	server  *testnats.Granted
	public  string
	hold    *testnats.ReplyHold
	subject string
}

func startRefusedStoredPublisher(t *testing.T, denied string, options ...ConnectOption) *storedPublisher {
	t.Helper()
	seed, public := testnats.User(t)
	p := &storedPublisher{public: public, subject: contracts.AgentSubject(contracts.NoProject, "ses_hidden_refusal")}
	refusing := refusingGrant()
	refusing.Publish.Deny = append(refusing.Publish.Deny, cmp.Or(denied, p.subject))
	p.server = testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refusing})
	js, err := testnats.Connect(t, p.server.AdminURL).JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	p.hold = testnats.StartReplyHold(t, p.server.URL())
	p.client, err = Connect([]string{p.hold.URL()}, append(options, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(p.client.Close)
	testwait.Eventually(t, "the client to handle its first connect", func() bool {
		conn := p.client.ConnectedConn()
		p.client.heard.mu.Lock()
		defer p.client.heard.mu.Unlock()
		return conn != nil && p.client.heard.handled[conn].begun
	})
	return p
}

type publishAnswer struct {
	Ack StoredAck
	Err error
}

func (p *storedPublisher) publish(t *testing.T) <-chan publishAnswer {
	ctx, answered := testwait.Context(t), make(chan publishAnswer, 1)
	go func() {
		ack, err := p.client.PublishStoredAck(ctx, p.subject, contracts.Envelope{EventID: "evt_hidden_refusal", Topic: p.subject}, "hidden-refusal")
		answered <- publishAnswer{Ack: ack, Err: err}
	}()
	return answered
}

func drawRefusal(t *testing.T, conn *nats.Conn, subject string) {
	t.Helper()
	if err := conn.Publish(subject, nil); err != nil {
		t.Fatalf("publish the refused message to %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the refused message to %s: %v", subject, err)
	}
	if publishDenial(conn.LastError(), subject) == nil {
		t.Fatalf("the connection's last error is %v, want the refusal of %s", conn.LastError(), subject)
	}
}

type heldRefusal struct {
	subject string
	release func()
	handled <-chan error
}

func holdRefusal(t *testing.T, conn *nats.Conn, subject string) *heldRefusal {
	t.Helper()
	release, handled := holdErrors(t, conn)
	drawRefusal(t, conn, subject)
	return &heldRefusal{subject: subject, release: release, handled: handled}
}

func (refusal *heldRefusal) handle(t *testing.T) {
	t.Helper()
	refusal.release()
	if got := testwait.Receive(t, "the client to handle the refusal of "+refusal.subject, refusal.handled); publishDenial(got, refusal.subject) == nil {
		t.Fatalf("the client handled %v, want the refusal of %s", got, refusal.subject)
	}
}

func holdReconnects(t *testing.T, conn *nats.Conn) (handleOne, release func()) {
	t.Helper()
	handle, gate := conn.Opts.ReconnectedCB, make(chan struct{}, 1)
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	conn.SetReconnectHandler(func(nc *nats.Conn) {
		<-gate
		handle(nc)
	})
	return func() { gate <- struct{}{} }, release
}

func reconnect(t *testing.T, conn *nats.Conn) {
	t.Helper()
	before := conn.Stats().Reconnects
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	testwait.Eventually(t, "the connection to be back", func() bool { return conn.Stats().Reconnects > before && conn.IsConnected() })
}

func TestAnOlderRefusalHandledAfterTheSendNeverAnswersAStoredPublish(t *testing.T) {
	t.Parallel()
	inBackground := []ConnectOption{WithConnectInBackground()}
	for _, row := range []struct {
		name           string
		options        []ConnectOption
		before, behind []connStep
		reconnected    bool
		reconnects     bool
	}{
		{name: "it is the last error of the connection"},
		{name: "another refusal hides it", behind: []connStep{refusedPublish}},
		{name: "a slow consumer hides it and one came before it", before: []connStep{slowConsumer}, behind: []connStep{slowConsumer}},
		{name: "a reconnect came after it", reconnects: true},
		{name: "it came between two reconnects", reconnected: true, reconnects: true},
		{name: "a reconnect came after it in a client that connects in the background", options: inBackground, reconnects: true},
		{name: "it came between two reconnects of a client that connects in the background", options: inBackground, reconnected: true, reconnects: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startRefusedStoredPublisher(t, "", row.options...)
			conn := p.client.Connection()
			for _, step := range row.before {
				step(t, conn)
			}
			handleOneReconnect, handleReconnects := holdReconnects(t, conn)
			if row.reconnected {
				reconnect(t, conn)
			}
			older := holdRefusal(t, conn, p.subject)
			for _, step := range row.behind {
				step(t, conn)
			}
			p.server.Regrant(t, testnats.GrantedUser{Public: p.public, Grant: refusingGrant()})
			if row.reconnects {
				reconnect(t, conn)
			}

			held := p.hold.Hold(p.subject)
			answered := p.publish(t)
			testwait.Receive(t, "the hold to withhold the stream's acknowledgement", held.Withheld())
			if row.reconnected {
				handleOneReconnect()
			}
			older.handle(t)
			testwait.Quiet(t, "an answer to the stored publish before its acknowledgement", answered, 500*time.Millisecond,
				"an older refusal of the subject that counts ends the publish once the client has handled it")
			handleReconnects()
			p.hold.Drop()
			want := StoredAck{Sequence: 1, Duplicate: true, Resent: true}
			if got := testwait.Receive(t, "the stored publish's answer after the drop took its acknowledgement", answered); got.Err != nil || got.Ack != want {
				t.Fatalf("the publish that the stream stored = %+v, %v, want %+v and no error", got.Ack, got.Err, want)
			}
		})
	}
}

func TestAnOlderRefusalHandledWhileTheLinkIsDownNeverAnswersAStoredPublish(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]ConnectOption{"a client": nil, "a client that connects in the background": {WithConnectInBackground()}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var beforeSend atomic.Pointer[func()]
			p := startRefusedStoredPublisher(t, "", append(options, clientOption(func(o *connectOpts) {
				o.beforeRequestSend = func() {
					if hook := beforeSend.Swap(nil); hook != nil {
						(*hook)()
					}
				}
			}))...)
			conn, tries := p.client.Connection(), make(chan struct{})
			again := sync.OnceFunc(func() { close(tries) })
			t.Cleanup(again)
			conn.Opts.CustomReconnectDelayCB = func(int) time.Duration {
				<-tries
				return 0
			}
			older := holdRefusal(t, conn, p.subject)
			p.server.Regrant(t, testnats.GrantedUser{Public: p.public, Grant: refusingGrant()})
			down := make(chan uint64, 1)
			cut := func() {
				p.hold.Cut()
				testwait.Eventually(t, "the link to be down", func() bool { return conn.Status() == nats.RECONNECTING && conn.LastError() == nil })
				down <- p.client.reconnectWaits.Load()
			}
			beforeSend.Store(&cut)

			answered := p.publish(t)
			waits := testwait.Receive(t, "the link to go down right before the send", down)
			testwait.Eventually(t, "the publish to wait for the link after its send failed", func() bool { return p.client.reconnectWaits.Load() > waits })
			older.handle(t)
			testwait.Quiet(t, "an answer to the stored publish while the link is down", answered, 500*time.Millisecond,
				"an older refusal that counts ends the publish once the client has handled it, though nothing of the publish was sent")
			p.hold.Restore()
			again()
			if got := testwait.Receive(t, "the stored publish's answer once the link is back", answered); got.Err != nil || got.Ack.Sequence != 1 {
				t.Fatalf("the publish that the stream takes once the link is back = %+v, %v, want sequence 1 and no error", got.Ack, got.Err)
			}
		})
	}
}

func TestAStoredPublishsOwnRefusalEndsItBesideAnother(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		older, hidden bool
	}{
		{name: "another refusal hides it", hidden: true},
		{name: "the client has not handled an older one", older: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startRefusedStoredPublisher(t, "", WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))))
			conn := p.client.Connection()
			release, _ := holdErrors(t, conn)
			if row.older {
				drawRefusal(t, conn, p.subject)
			}
			answered := p.publishRefused(t)
			if row.hidden {
				drawRefusal(t, conn, hidingSubject)
			}
			release()
			requireDenied(t, answered)
		})
	}
}

func (p *storedPublisher) publishRefused(t *testing.T) <-chan publishAnswer {
	t.Helper()
	conn := p.client.Connection()
	before := conn.LastError()
	answered := p.publish(t)
	testwait.Eventually(t, "the server to refuse the stored publish", func() bool {
		last := conn.LastError()
		return !SameError(last, before) && publishDenial(last, p.subject) != nil
	})
	return answered
}

func requireDenied(t *testing.T, answered <-chan publishAnswer) {
	t.Helper()
	got := testwait.Receive(t, "the refused publish to end: its limit runs on a clock that stands still", answered)
	if !errors.Is(got.Err, ErrPublishDenied) || errors.Is(got.Err, ErrUnacknowledged) {
		t.Fatalf("the stored publish that NATS refused = %v, want ErrPublishDenied and not ErrUnacknowledged", got.Err)
	}
}

func TestARefusedStoredPublishAfterASlowConsumerWaitsOnceForAnAnswer(t *testing.T) {
	t.Parallel()
	limits := clocktest.New(time.Unix(0, 0))
	p := startRefusedStoredPublisher(t, "", WithPublishAcknowledgementClock(limits))
	slowConsumer(t, p.client.Connection())
	first := p.publishRefused(t)
	testwait.Quiet(t, "an answer to the refused publish before its limit", first, 500*time.Millisecond,
		"nothing tells its refusal from one that the client had still to handle, and that one answers no publish")
	limits.Advance(PublishBound)
	if got := testwait.Receive(t, "the refused publish to end at its limit", first); !errors.Is(got.Err, ErrUnacknowledged) {
		t.Fatalf("the refused publish at its limit = %v, want ErrUnacknowledged", got.Err)
	}
	requireDenied(t, p.publishRefused(t))
}

func TestAWatchStartsAnewAfterAnErrorHandledDuringItsStart(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nats.ErrPermissionViolation, nats.ErrSlowConsumer, nats.ErrBadHeaderMsg} {
		heard, conn := &heardErrors{}, &nats.Conn{}
		seen := heard.handled[conn].events
		heard.hear(conn, err)
		if heard.open(&errorWatch{errors: heard, conn: conn, seen: seen, before: err}) {
			t.Errorf("a watch started with %q as the last error, though the client had handled it meanwhile, and no later callback can report it", err)
		}
	}
}

func TestAClientRefusesTheOptionThatHidesRefusedSubscriptions(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "", nil, true)
	client, err := Connect([]string{uri}, WithRefusedSubscriptions())
	if err == nil {
		client.Close()
	}
	if !errors.Is(err, errRefusalsNeedDial) {
		t.Fatalf("a client that hides refused subscriptions from itself connects: %v, want %v", err, errRefusalsNeedDial)
	}
}
