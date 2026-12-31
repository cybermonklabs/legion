package bus

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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

func behindTheAnswer(t *testing.T, conn *nats.Conn, steps []connStep) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Errorf("flush the subscription: %v", err)
		return
	}
	for _, step := range steps {
		step(t, conn)
	}
}

func subscribeBefore(t *testing.T, conn *nats.Conn, steps []connStep) func() (*nats.Subscription, error) {
	return func() (*nats.Subscription, error) {
		sub, err := conn.SubscribeSync(hiddenSubject)
		if err == nil {
			behindTheAnswer(t, conn, steps)
		}
		return sub, err
	}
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
			_, err := client.SubscribeAccepted(testwait.Context(t), client.Connection, hiddenSubject, subscribeBefore(t, conn, row.behind))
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
			_, accepted, err := client.sendCore(registration, client.Conn, client.js, reconnectsOf(client.Conn))
			if err != nil || accepted == row.refused {
				t.Fatalf("the core subscription: accepted %t, %v, want refused %t", accepted, err, row.refused)
			}
		})
	}
}

func TestASubscriptionWhoseHidingErrorIsNotHandledIsNotAccepted(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant(hiddenSubject))
	conn := client.Connection()
	holdErrors(t, conn)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
	defer cancel()
	if _, err := client.SubscribeAccepted(ctx, client.Connection, hiddenSubject, subscribeBefore(t, conn, []connStep{refusedPublish})); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the refused subscription, whose refusal the client has not handled = %v, want %v", err, context.DeadlineExceeded)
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
			current := client.Connection()
			_, err = client.SubscribeAccepted(testwait.Context(t), func() *nats.Conn { return current }, hiddenSubject, func() (*nats.Subscription, error) {
				current = conn
				return subscribeBefore(t, conn, row.behind)()
			})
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

func holdReconnects(t *testing.T, conn *nats.Conn) (release func()) {
	t.Helper()
	handle, gate := conn.Opts.ReconnectedCB, make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	conn.SetReconnectHandler(func(nc *nats.Conn) {
		<-gate
		handle(nc)
	})
	return release
}

func TestAnOlderRefusalHandledAfterTheSendNeverAnswersAStoredPublish(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		before, behind []connStep
		reconnects     bool
	}{
		{name: "it is the last error of the connection"},
		{name: "another refusal hides it", behind: []connStep{refusedPublish}},
		{name: "a slow consumer hides it and one came before it", before: []connStep{slowConsumer}, behind: []connStep{slowConsumer}},
		{name: "a reconnect came after it", reconnects: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startRefusedStoredPublisher(t, "")
			conn := p.client.Connection()
			for _, step := range row.before {
				step(t, conn)
			}
			older := holdRefusal(t, conn, p.subject)
			for _, step := range row.behind {
				step(t, conn)
			}
			p.server.Regrant(t, testnats.GrantedUser{Public: p.public, Grant: refusingGrant()})
			handleReconnect := func() {}
			if row.reconnects {
				handleReconnect = holdReconnects(t, conn)
				if err := conn.ForceReconnect(); err != nil {
					t.Fatalf("reconnect: %v", err)
				}
				testwait.Eventually(t, "the connection to be back", func() bool { return conn.Stats().Reconnects == 1 && conn.IsConnected() })
			}

			held := p.hold.Hold(p.subject)
			answered := p.publish(t)
			testwait.Receive(t, "the hold to withhold the stream's acknowledgement", held.Withheld())
			older.handle(t)
			testwait.Quiet(t, "an answer to the stored publish before its acknowledgement", answered, 500*time.Millisecond,
				"an older refusal of the subject that counts ends the publish once the client has handled it")
			handleReconnect()
			p.hold.Drop()
			want := StoredAck{Sequence: 1, Duplicate: true, Resent: true}
			if got := testwait.Receive(t, "the stored publish's answer after the drop took its acknowledgement", answered); got.Err != nil || got.Ack != want {
				t.Fatalf("the publish that the stream stored = %+v, %v, want %+v and no error", got.Ack, got.Err, want)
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
