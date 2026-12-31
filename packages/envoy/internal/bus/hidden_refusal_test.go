package bus

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenSubject  = "hidden.asked"
	hidingSubject  = "hidden.other"
	hiddenSubQueue = "hidden-queue"
)

const refusedRequestBound = 10 * time.Second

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

type collidingContext struct {
	context.Context
	conn    *nats.Conn
	sent    uint64
	collide func()
}

func (c *collidingContext) Deadline() (time.Time, bool) {
	if collide := c.collide; collide != nil && c.conn.Stats().OutMsgs != c.sent {
		c.collide = nil
		collide()
	}
	return c.Context.Deadline()
}

func behindItsPublish(t *testing.T, conn *nats.Conn, collide func(ctx context.Context)) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), refusedRequestBound)
	t.Cleanup(cancel)
	return &collidingContext{Context: ctx, conn: conn, sent: conn.Stats().OutMsgs, collide: func() { collide(ctx) }}
}

func publishRefusedBehind(t *testing.T, conn *nats.Conn) context.Context {
	t.Helper()
	return behindItsPublish(t, conn, func(context.Context) {
		if err := conn.Publish(hidingSubject, nil); err != nil {
			t.Errorf("publish the message whose refusal hides the other: %v", err)
		}
	})
}

type requester struct {
	name string
	ask  func(ctx context.Context, client *Client, subject string) (*nats.Msg, error)
}

func requesters() []requester {
	return []requester{
		{"the client", func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
			return client.requestConfirmed(ctx, subject, nil)
		}},
		{"a caller with the connection alone", func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
			return RequestConfirmedOnConn(ctx, client.Connection(), subject, nil)
		}},
	}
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

func TestTwoRequestsRefusedAtOneMomentBothEndAtOnce(t *testing.T) {
	t.Parallel()
	for _, by := range requesters() {
		t.Run(by.name, func(t *testing.T) {
			t.Parallel()
			client := connectRefused(t, refusingGrant())
			sentAt := time.Now()
			var second error
			_, first := by.ask(behindItsPublish(t, client.Connection(), func(ctx context.Context) {
				_, second = by.ask(ctx, client, hidingSubject)
			}), client, hiddenSubject)
			for _, answer := range []struct {
				subject string
				err     error
			}{{hiddenSubject, first}, {hidingSubject, second}} {
				var denied *publishDenied
				if !errors.As(answer.err, &denied) || denied.subject != answer.subject {
					t.Errorf("the refused request to %s, sent together with another refused one = %v, want ErrPublishDenied naming its own subject", answer.subject, answer.err)
				}
			}
			if client.deniedPublish(hiddenSubject, sentAt) == nil {
				t.Errorf("the client's record holds no refusal of %s once the request has answered it: a reader around the request finds nothing", hiddenSubject)
			}
		})
	}
}

func TestAnOlderRefusalNeverAnswersALaterRequest(t *testing.T) {
	t.Parallel()
	for _, by := range requesters() {
		t.Run(by.name, func(t *testing.T) {
			t.Parallel()
			olderRefusalNeverAnswers(t, by)
		})
	}
}

func olderRefusalNeverAnswers(t *testing.T, by requester) {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refusingGrant()})
	client, err := Connect([]string{server.URL()}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	if _, err := by.ask(publishRefusedBehind(t, conn), client, hiddenSubject); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the request that NATS refused beside another = %v, want ErrPublishDenied", err)
	}

	release, handled := holdErrors(t, conn)
	if err := conn.Publish(hiddenSubject, nil); err != nil {
		t.Fatalf("publish the older refused message: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the older refused message: %v", err)
	}
	if publishDenial(conn.LastError(), hiddenSubject) == nil {
		t.Fatalf("the connection's last error is %v, want the older refusal of %s", conn.LastError(), hiddenSubject)
	}
	granted := refusingGrant()
	granted.Publish.Deny = []string{hidingSubject}
	server.Regrant(t, testnats.GrantedUser{Public: public, Grant: granted})
	responder := testnats.Connect(t, server.AdminURL)
	t.Cleanup(responder.Close)
	taken := make(chan *nats.Msg, 1)
	if _, err := responder.Subscribe(hiddenSubject, func(msg *nats.Msg) { taken <- msg }); err != nil {
		t.Fatalf("subscribe the responder: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the responder's subscription: %v", err)
	}

	answered := make(chan string, 1)
	ctx := publishRefusedBehind(t, conn)
	go func() {
		reply, err := by.ask(ctx, client, hiddenSubject)
		if err != nil {
			answered <- "error: " + err.Error()
			return
		}
		answered <- string(reply.Data)
	}()
	request := testwait.Receive(t, "the responder to take the granted request", taken)
	release()
	for _, refused := range []string{hiddenSubject, hidingSubject} {
		if got := testwait.Receive(t, "the client to handle the refusal of "+refused, handled); publishDenial(got, refused) == nil {
			t.Fatalf("the client handled %v, want the refusal of %s", got, refused)
		}
	}
	testwait.Quiet(t, "an answer to the granted request before its reply", answered, time.Second,
		"an older refusal of the subject that counts ends the request once the client has handled both")
	if err := request.Respond([]byte("reply")); err != nil {
		t.Fatalf("respond: %v", err)
	}
	if got := testwait.Receive(t, "the granted request's reply", answered); got != "reply" {
		t.Fatalf("the granted request's answer is %q, want its reply", got)
	}
}

func TestARefusalThatAnotherHidesEndsEachKindOfRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ask  func(ctx context.Context, client *Client) error
	}{
		{"a core request", func(ctx context.Context, client *Client) error {
			_, err := client.RequestCore(ctx, hiddenSubject, client.Connection().NewInbox(), nil)
			return err
		}},
		{"a stored forward", func(ctx context.Context, client *Client) error {
			forward, err := client.StartRequestStoredWithin(ctx, hiddenSubject, contracts.Envelope{EventID: "evt_hidden", Topic: hiddenSubject}, "hidden-forward", Keep{})
			if err != nil {
				return err
			}
			if _, err = forward.Wait(); !errors.Is(err, ErrForwardNotStored) {
				return errors.New("the forward's answer is not ErrForwardNotStored: " + err.Error())
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := connectRefused(t, refusingGrant())
			if err := row.ask(publishRefusedBehind(t, client.Connection()), client); !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("%s that NATS refused beside another = %v, want ErrPublishDenied", row.name, err)
			}
		})
	}
}

func TestASubscriptionBesideAnotherRefusalIsJudgedByItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		deny  []string
		held  bool
		wants error
	}{
		{name: "refused", deny: []string{hiddenSubject}, wants: ErrSubscriptionRefused},
		{name: "granted"},
		{name: "refused, and the client has not handled the errors", deny: []string{hiddenSubject}, held: true, wants: context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := connectRefused(t, refusingGrant(row.deny...))
			conn := client.Connection()
			bound := refusedRequestBound
			if row.held {
				bound = 200 * time.Millisecond
				holdErrors(t, conn)
			}
			ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
			defer cancel()
			_, err := client.SubscribeAccepted(ctx, client.Connection, hiddenSubject, func() (*nats.Subscription, error) {
				sub, err := conn.SubscribeSync(hiddenSubject)
				if err != nil {
					return sub, err
				}
				return sub, conn.Publish(hidingSubject, nil)
			})
			if !errors.Is(err, row.wants) {
				t.Fatalf("the %s subscription, with a refused publish behind it = %v, want %v", row.name, err, row.wants)
			}
		})
	}
}

func TestACoreSendBesideAnotherRefusalIsJudgedByItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		deny     []string
		accepted bool
	}{
		{name: "granted", accepted: true},
		{name: "refused", deny: []string{hiddenSubject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var client *Client
			client = connectRefused(t, refusingGrant(row.deny...), clientOption(func(o *connectOpts) {
				o.beforeCoreSendFlush = func() {
					if err := client.Conn.Publish(hidingSubject, nil); err != nil {
						t.Errorf("publish the refused message: %v", err)
					}
				}
			}))
			registration := recoverableSubscription{transport: coreSubscription, subject: hiddenSubject, queue: hiddenSubQueue, handler: func(*nats.Msg) {}}
			_, accepted, err := client.sendCore(registration, client.Conn, client.js, reconnectsOf(client.Conn))
			if err != nil || accepted != row.accepted {
				t.Fatalf("the %s subscription, with a refused publish behind it: accepted %v, %v, want %v", row.name, accepted, err, row.accepted)
			}
		})
	}
}

func relayRefusedPublishBehindRoleLane(t *testing.T, target string) string {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse the server's URL %s: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	host := server.Host
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() {
				defer client.Close()
				_, _ = io.Copy(client, upstream)
			}()
			go func() {
				defer upstream.Close()
				lines := bufio.NewReader(client)
				for {
					line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
					if err != nil {
						return
					}
					sent := append(line, payload...)
					if strings.EqualFold(fields[0], "SUB") && fields[1] == contracts.RoleTopicPrefix+">" {
						sent = append(sent, "PUB "+hidingSubject+" 0\r\n\r\n"...)
					}
					if _, err := upstream.Write(sent); err != nil {
						return
					}
				}
			}()
		}
	}()
	server.Host = listener.Addr().String()
	return server.String()
}

func TestARoleLaneBesideAnotherRefusalOpensInTheQueueItsGrantAllows(t *testing.T) {
	t.Parallel()
	const machine = "hidden-refusal-machine"
	for _, row := range []struct{ name, queue string }{
		{"shared queue granted", RoleLaneQueue},
		{"shared queue refused", ListenerQueue(machine)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			grant := refusingGrant()
			grant.Subscribe.Allow = []string{"_INBOX.>", contracts.RoleTopicPrefix + "> " + row.queue}
			server := testnats.StartGrantedAnonymously(t, grant)
			lane, queue, err := ConnectRoleLane([]string{relayRefusedPublishBehindRoleLane(t, server.URL())}, machine, func(*nats.Msg) {})
			if err != nil {
				t.Fatalf("%s, with a refused publish behind the subscription: %v, want a lane in %q", row.name, err, row.queue)
			}
			t.Cleanup(lane.Close)
			if queue != row.queue {
				t.Fatalf("%s: the lane opened in %q, want %q", row.name, queue, row.queue)
			}
		})
	}
}

func TestAReadOfTheStreamsSubjectsIsNotRefusedByAnOlderRefusal(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	refusing := refusingGrant()
	refusing.Publish.Deny = append(refusing.Publish.Deny, streamInfoSubject)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refusing})
	client, err := Connect([]string{server.URL()}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	if client.readDeployedSubjects(testwait.Context(t), conn, refusedRequestBound) || publishDenial(conn.LastError(), streamInfoSubject) == nil {
		t.Fatalf("the read under a grant without %s is not refused, and the connection's last error is %v", streamInfoSubject, conn.LastError())
	}
	server.Regrant(t, testnats.GrantedUser{Public: public, Grant: refusingGrant()})
	if !client.readDeployedSubjects(testwait.Context(t), conn, refusedRequestBound) {
		t.Fatal("the read that the stream's absence answered counts as refused: the older refusal answered it")
	}
}

type storedPublisher struct {
	client  *Client
	server  *testnats.Granted
	public  string
	hold    *testnats.ReplyHold
	subject string
}

func startRefusedStoredPublisher(t *testing.T, options ...ConnectOption) *storedPublisher {
	t.Helper()
	seed, public := testnats.User(t)
	p := &storedPublisher{public: public, subject: contracts.AgentSubject(contracts.NoProject, "ses_hidden_refusal")}
	refusing := refusingGrant()
	refusing.Publish.Deny = append(refusing.Publish.Deny, p.subject)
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

func TestAnOlderRefusalHandledAfterTheSendNeverAnswersAStoredPublish(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hidden bool
	}{
		{name: "it is the connection's last error"},
		{name: "another refusal hides it", hidden: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := startRefusedStoredPublisher(t)
			conn := p.client.Connection()
			older := []*heldRefusal{holdRefusal(t, conn, p.subject)}
			if row.hidden {
				older = append(older, holdRefusal(t, conn, hidingSubject))
			}
			p.server.Regrant(t, testnats.GrantedUser{Public: p.public, Grant: refusingGrant()})

			held := p.hold.Hold(p.subject)
			answered := p.publish(t)
			testwait.Receive(t, "the hold to withhold the stream's acknowledgement", held.Withheld())
			for _, refusal := range older {
				refusal.release()
				if got := testwait.Receive(t, "the client to handle the refusal of "+refusal.subject, refusal.handled); publishDenial(got, refusal.subject) == nil {
					t.Fatalf("the client handled %v, want the refusal of %s", got, refusal.subject)
				}
				testwait.Quiet(t, "an answer to the stored publish before its acknowledgement", answered, 500*time.Millisecond,
					"an older refusal of the subject that counts ends the publish once the client has handled it")
			}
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
			p := startRefusedStoredPublisher(t, WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))))
			conn := p.client.Connection()
			release, _ := holdErrors(t, conn)
			if row.older {
				drawRefusal(t, conn, p.subject)
			}
			before := conn.LastError()
			answered := p.publish(t)
			testwait.Eventually(t, "the server to refuse the stored publish", func() bool {
				last := conn.LastError()
				return !SameError(last, before) && publishDenial(last, p.subject) != nil
			})
			if row.hidden {
				drawRefusal(t, conn, hidingSubject)
			}
			release()
			got := testwait.Receive(t, "the refused publish to end: its limit runs on a clock that the row never moves", answered)
			if !errors.Is(got.Err, ErrPublishDenied) || errors.Is(got.Err, ErrUnacknowledged) {
				t.Fatalf("the stored publish that NATS refused = %v, want ErrPublishDenied and not ErrUnacknowledged", got.Err)
			}
		})
	}
}
