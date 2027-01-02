//go:build testhooks

package bus

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeptCopyReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	subject := KeptRoleSubject(fmt.Sprintf("lost-kept-copy-read-%d", time.Now().UnixNano()))
	stored, err := owner.JS().Publish(subject, []byte(`{"copy":1}`))
	if err != nil {
		t.Fatalf("store a kept copy on %s: %v", subject, err)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, storedMessageAPI)
	client, err := Connect([]string{relay.URL()}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	waiting := make(chan struct{}, 1)
	replyWait := func() {
		if relay.Sent() == 1 {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

	relay.Arm(1)
	answers := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		_, err := client.LastStoredMessage(ctx, subject)
		return err
	}, nil)
	testwait.UntilBeforeAnswer(t, "the read to enter its connection-watched wait for the reply",
		"a read of a kept lane", answers, func() (bool, bool) {
			select {
			case <-waiting:
				return true, true
			default:
				return false, false
			}
		})
	relay.RequireLostAtTheDrop(t, "a read of a kept lane", conn, answers, ErrRequestLostWithConnection)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the lost read sent %d requests, want one: a request that may have reached the server is not sent again", sent)
	}

	ctx := testwait.Context(t)
	read, err := client.NextStoredMessage(ctx, subject, stored.Sequence)
	if err != nil {
		t.Fatalf("the read of the kept copy again after the reconnect = %v, want an answer", err)
	}
	if read.Sequence != stored.Sequence {
		t.Fatalf("the read of the kept copy again after the reconnect answered sequence %d, want %d, the copy stored on %s", read.Sequence, stored.Sequence, subject)
	}
}

func TestARequestWithoutAdmissionKeepsItsWatchAcrossAReconnectBeforeSend(t *testing.T) {
	t.Parallel()
	const durable = "without-admission-watch"
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", durable))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var hookConn atomic.Pointer[nats.Conn]
	var cut sync.Once
	client, err := Connect([]string{relay.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour),
		withBeforeRequestSend(func() {
			conn := hookConn.Load()
			if conn == nil {
				return
			}
			cut.Do(func() {
				connected := conn.StatusChanged(nats.CONNECTED)
				defer conn.RemoveStatusListener(connected)
				relay.Drop()
				select {
				case <-connected:
				case <-ctx.Done():
				}
			})
		}))...)
	if err != nil {
		t.Fatalf("connect the watched read's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	before := conn.Stats().Reconnects
	hookConn.Store(conn)
	relay.Arm(1)
	returned := make(chan error, 1)
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the watched no-admission read's goroutine to finish", done)
	})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			return client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
		})
		returned <- err
	}()
	err = testwait.Receive(t, "the no-admission read to report the reconnect completed inside its pre-send hook", returned)
	if !errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the no-admission read answered %v after its pre-send reconnect, want the watched in-flight loss", err)
	}
	if ctx.Err() != nil || conn.Stats().Reconnects == before {
		t.Fatalf("control: the caller ended (%v) or the pre-send reconnect never completed", ctx.Err())
	}
}

type drainedOnceSent struct {
	context.Context
	sent  func() bool
	drain func()
}

func (c drainedOnceSent) Err() error {
	if c.sent() {
		c.drain()
	}
	return c.Context.Err()
}

// Each connection is drained once its question's answer has come and before the question reads it.
func TestAQuestionReadsTheAnswerThatADrainLeftUnread(t *testing.T) {
	t.Parallel()
	const answer = `{"stream":"test_drain","seq":7}`
	checked := func(reply *nats.Msg, err error) error {
		if err == nil && string(reply.Data) != answer {
			return fmt.Errorf("the answer is %q", reply.Data)
		}
		return err
	}
	for question, ask := range map[string]func(ctx context.Context, client *Client, subject string, drain func()) error{
		"a confirmed request": func(ctx context.Context, client *Client, subject string, drain func()) error {
			client.replyWaitBegins.Store(&drain)
			defer client.replyWaitBegins.Store(nil)
			return checked(client.requestConfirmed(ctx, subject, nil))
		},
		"a request on its own reply": func(ctx context.Context, client *Client, subject string, drain func()) error {
			conn := client.Connection()
			before := conn.Stats().OutMsgs
			sent := func() bool { return conn.Stats().OutMsgs > before }
			return checked(askOnce(drainedOnceSent{ctx, sent, drain}, conn, TransferReplyPrefix, &nats.Msg{Subject: subject}))
		},
		"a stored forward": func(ctx context.Context, client *Client, subject string, drain func()) error {
			forward, err := client.StartRequestStoredWithin(ctx, subject, contracts.Envelope{EventID: "evt-drained", Topic: subject}, "drained", Keep{})
			if err != nil {
				return err
			}
			drain()
			stored, err := forward.Wait()
			if err == nil && stored.Sequence != 7 {
				return fmt.Errorf("the forward is stored at %d", stored.Sequence)
			}
			return err
		},
	} {
		for name, want := range map[string]error{"is answered": nil, "asks a subject that nobody serves": nats.ErrNoResponders} {
			t.Run(question+" that "+name, func(t *testing.T) {
				t.Parallel()
				client, responder := requestCoreClient(t)
				subject, responded := "test.drained."+rand.Text(), make(chan error, 1)
				if want == nil {
					if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
						responded <- errors.Join(msg.Respond([]byte(answer)), responder.Flush())
					}); err != nil {
						t.Fatalf("serve the subject: %v", err)
					}
					flushConn(t, "the responder's subscription", responder)
				}
				drain := sync.OnceFunc(func() {
					if want == nil {
						if err := testwait.Receive(t, "the answer to reach the server", responded); err != nil {
							t.Fatalf("answer the question: %v", err)
						}
					}
					drainToItsEnd(t, client.Connection())
				})
				if err := ask(testwait.Context(t), client, subject, drain); !errors.Is(err, want) || (err == nil) != (want == nil) {
					t.Fatalf("the question = %v, want %v", err, want)
				}
			})
		}
	}
}

func TestAResendThatFailsLeavesTheAnswerToAnEarlierRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer *nats.Msg
		want   error
	}{
		{name: "answered", answer: &nats.Msg{Data: []byte("answer")}},
		{name: "answered by no responder", answer: &nats.Msg{Header: nats.Header{"Status": []string{"503"}}}, want: nats.ErrNoResponders},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject := fmt.Sprintf("notifications.test.resend-fails.%d", len(row.answer.Data))
			responder := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(responder.Close)
			asked, err := responder.SubscribeSync(subject)
			if err != nil {
				t.Fatalf("subscribe the responder: %v", err)
			}
			flushConn(t, "the responder's subscription", responder)
			clk := clocktest.New(time.Now())
			client := testServerClient(t, WithClock(clk), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
			type ownRequest struct{}
			ctx, end := context.WithCancel(context.WithValue(testnats.Context(t), ownRequest{}, true))
			defer end()
			sends := 0
			before := func(requestCtx context.Context) {
				if requestCtx.Value(ownRequest{}) == nil {
					return
				}
				if sends++; sends != 2 {
					return
				}
				first, err := asked.NextMsgWithContext(testnats.Context(t))
				if err != nil {
					t.Fatalf("take the first request: %v", err)
				}
				if err := first.RespondMsg(row.answer); err != nil {
					t.Fatalf("answer the first request: %v", err)
				}
				flushConn(t, "the responder's answer", responder)
				flushConn(t, "the client's connection once the answer came", client.Connection())
				end()
			}
			client.beforeConfirmedPublish.Store(&before)
			t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })

			type ended struct {
				reply *nats.Msg
				err   error
			}
			ends := make(chan ended, 1)
			began := clk.Now()
			go func() {
				reply, err := client.requestRead(ctx, subject, nil, leaderReadTry)
				ends <- ended{reply, err}
			}()
			clk.AwaitArmedAt(t, "the read's wait before it asks again", began.Add(time.Second))
			clk.Advance(time.Second)
			got := testwait.Receive(t, "the read to end", ends)
			if !errors.Is(got.err, row.want) || (got.err == nil) != (row.want == nil) || (got.err == nil && string(got.reply.Data) != "answer") {
				t.Fatalf("a read whose first request was %s before its second failed (%d sends) answered %v, want what the first request was answered (%v)", row.name, sends, got.err, row.want)
			}
		})
	}
}

func TestAConfirmedRequestWhoseConnectionIsLostBeforeItsPublishSendsNothingUnderThatWatch(t *testing.T) {
	t.Parallel()
	type lossCase struct {
		form confirmedRequestForm
		down bool
	}
	var cases []lossCase
	for _, form := range confirmedRequestForms("ses_lost_before_publish") {
		cases = append(cases, lossCase{form: form})
		if form.retries {
			back, down := form, form
			back.name, back.mark = form.name+" under its caller's lock, its connection back", WithLockHeld
			down.name, down.mark = form.name+" under its caller's lock, its connection still down", WithLockHeld
			cases = append(cases, lossCase{form: back}, lossCase{form: down, down: true})
		}
	}
	for _, lost := range cases {
		form := lost.form
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect the stream's owner: %v", err)
			}
			t.Cleanup(owner.Close)
			served := form.setUp(t, owner)
			hold := testnats.StartReplyHold(t, uri)
			client, err := Connect([]string{hold.URL()}, WithStreamSubjectsRefresh(time.Hour))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			entered, release := make(chan struct{}), make(chan struct{})
			var first, released sync.Once
			var attempts atomic.Int64
			letGo := func() { released.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			begins := func(requestCtx context.Context) {
				attempts.Add(1)
				held := false
				first.Do(func() { held = true })
				if !held {
					return
				}
				close(entered)
				<-release
				<-requestCtx.Done()
			}
			client.beforeConfirmedPublish.Store(&begins)
			t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
			reconnects := conn.Stats().Reconnects
			ctx := form.marked(testnats.Context(t))
			answers := make(chan error, 1)
			go func() { answers <- form.call(ctx, client) }()
			testwait.Receive(t, "the request's confirmed publish to begin", entered)
			if lost.down {
				hold.Cut()
				t.Cleanup(hold.Restore)
				testwait.Until(t, "the connection to read RECONNECTING once the hold was cut (the last read is its status)", func() (nats.Status, bool) {
					status := conn.Status()
					return status, status == nats.RECONNECTING
				})
			} else {
				hold.Drop()
				testwait.Until(t, "the client to reconnect through the hold (the last read is its reconnect count)", func() (uint64, bool) {
					count := conn.Stats().Reconnects
					return count, count > reconnects && conn.IsConnected()
				})
			}
			letGo()
			got := testwait.Receive(t, "the request's answer", answers)
			wantServed, wantAttempts := 0, int64(1)
			switch {
			case lost.down:
				if !errors.Is(got, ErrRequestLostWithConnection) || !RequestUnsent(got) || errors.Is(got, nats.ErrConnectionClosed) || ctx.Err() != nil {
					t.Errorf("a request made under its caller's lock whose connection was lost before its publish and is still down answered %v (the shared give-up came: %v), want the loss, unsent, and not nats.ErrConnectionClosed, before the shared give-up", got, ctx.Err())
				}
			case form.retries:
				wantServed, wantAttempts = 1, 2
				if got != nil || ctx.Err() != nil {
					t.Errorf("a request whose connection was lost before its publish answered %v (the shared give-up came: %v), want its reply, the request made again on the connection that came back", got, ctx.Err())
				}
			default:
				if !(errors.Is(got, ErrReconnecting) || (errors.Is(got, ErrRequestLostWithConnection) && RequestUnsent(got))) || ctx.Err() != nil {
					t.Errorf("a forward whose connection was lost before its publish answered %v (the shared give-up came: %v), want ErrReconnecting or the loss, unsent", got, ctx.Err())
				}
			}
			if took := served(t, client); took != wantServed {
				t.Errorf("the server took in the request %d times, want %d: the publish held as the connection was lost must send nothing", took, wantServed)
			}
			if began := attempts.Load(); began != wantAttempts {
				t.Errorf("the request began %d confirmed publishes, want %d: the held one, which sends nothing, and one more only for a request that makes itself again on a connection that came back", began, wantAttempts)
			}
		})
	}
}
