//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withBeforeRequestSend(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestSend = before })
}

func TestARequestRefusedBeforeItsSendWaitsForTheConnectionAndSendsOnce(t *testing.T) {
	t.Parallel()
	const wantReply = "answered"

	type requestForm struct {
		name string
		call func(ctx context.Context, client *Client, conn *nats.Conn, subject string, calls *atomic.Int64) (*nats.Msg, error)
	}
	forms := []requestForm{
		{
			name: "requestConfirmed",
			call: func(ctx context.Context, client *Client, _ *nats.Conn, subject string, _ *atomic.Int64) (*nats.Msg, error) {
				return client.requestConfirmed(ctx, subject, []byte("probe"))
			},
		},
		{
			name: "RequestCore",
			call: func(ctx context.Context, client *Client, conn *nats.Conn, subject string, _ *atomic.Int64) (*nats.Msg, error) {
				return client.RequestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"refused-send"}})
			},
		},
		{
			name: "RequestOnConnection",
			call: func(ctx context.Context, client *Client, conn *nats.Conn, subject string, calls *atomic.Int64) (*nats.Msg, error) {
				return RequestOnConnection(ctx, client, func(requestCtx context.Context) (*nats.Msg, error) {
					calls.Add(1)
					return conn.RequestWithContext(requestCtx, subject, nil)
				})
			},
		},
	}

	cases := []struct {
		name             string
		droppedAfterWait bool
	}{
		{name: "made_while_down", droppedAfterWait: false},
		{name: "dropped_after_its_wait", droppedAfterWait: true},
	}

	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					uri := testnats.URL(t)
					subject := "bus.refused-send." + form.name + "." + tc.name

					relay := testnats.StartUnansweredRelayOn(t, uri, subject)
					proxy := testnats.StartProxy(t, relay.URL())

					responder := testnats.Connect(t, uri)
					if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(wantReply))
					}); err != nil {
						t.Fatalf("subscribe the direct responder on %s: %v", subject, err)
					}
					if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
						t.Fatalf("flush the direct responder on %s: %v", subject, err)
					}

					ctx, cancel := context.WithCancel(testwait.Context(t))
					t.Cleanup(cancel)

					var (
						cutOnce  sync.Once
						hookConn atomic.Pointer[nats.Conn]
					)
					options := []ConnectOption{
						WithStreamSubjectsRefresh(time.Hour),
						WithReconnectWait(shortReconnectWait),
					}
					if tc.droppedAfterWait {
						options = append(options, withBeforeRequestSend(func() {
							conn := hookConn.Load()
							if conn == nil {
								return
							}
							cutOnce.Do(func() {
								reconnecting := conn.StatusChanged(nats.RECONNECTING)
								defer conn.RemoveStatusListener(reconnecting)
								proxy.Cut()
								if conn.Status() == nats.RECONNECTING {
									return
								}
								select {
								case <-reconnecting:
								case <-ctx.Done():
								}
							})
						}))
					}

					client, err := Connect([]string{proxy.URL()}, answered(t, options...)...)
					if err != nil {
						t.Fatalf("connect through the proxy and relay: %v", err)
					}
					t.Cleanup(client.Close)
					conn := client.Connection()
					if conn == nil {
						t.Fatalf("client has no NATS connection after Connect")
					}

					relay.Arm(0)
					if tc.droppedAfterWait {
						hookConn.Store(conn)
					} else {
						reconnecting := conn.StatusChanged(nats.RECONNECTING)
						proxy.Cut()
						if conn.Status() != nats.RECONNECTING {
							testwait.Receive(t, "the connection to report RECONNECTING after Cut", reconnecting)
						}
						conn.RemoveStatusListener(reconnecting)
					}

					waitsBefore := client.reconnectWaits.Load()
					var requestCalls atomic.Int64

					type answer struct {
						body string
						err  error
					}
					answers := make(chan answer, 1)
					done := make(chan struct{})
					t.Cleanup(func() {
						cancel()
						proxy.Restore()
						testwait.Receive(t, "the request goroutine to finish during cleanup", done)
					})
					go func() {
						defer close(done)
						reply, callErr := form.call(ctx, client, conn, subject, &requestCalls)
						var body string
						if reply != nil {
							body = string(reply.Data)
						}
						answers <- answer{body: body, err: callErr}
					}()

					failIfAnsweredWhileDown := func() {
						t.Helper()
						select {
						case got := <-answers:
							if tc.droppedAfterWait {
								t.Fatalf("the %s answered %q, %v after its connection dropped between its wait and its send; want it to wait for the connection and send once it is back", form.name, got.body, got.err)
							}
							t.Fatalf("the %s answered %q, %v while the connection was down; want it to wait for the connection and send once it is back", form.name, got.body, got.err)
						default:
						}
					}

					requireNothingSentWhileDown := func() {
						t.Helper()
						failIfAnsweredWhileDown()
						if !tc.droppedAfterWait {
							if calls := requestCalls.Load(); calls > 0 {
								t.Fatalf("RequestOnConnection made its request %d times while the connection was down; want none before the reconnect", calls)
							}
						}
						if sends := relay.Sent(); sends > 0 {
							t.Fatalf("the server had %d sends of the %s while the connection was down; want none", sends, form.name)
						}
					}

					testwait.Until(t, "reconnectWaits to rise while the connection is down", func() (uint64, bool) {
						requireNothingSentWhileDown()
						waits := client.reconnectWaits.Load()
						return waits, waits > waitsBefore
					})

					requireNothingSentWhileDown()

					proxy.Restore()

					got := testwait.Receive(t, "the request to answer once the connection is back", answers)
					if got.err != nil || got.body != wantReply {
						t.Fatalf("the %s answered %q, %v once the connection was back; want %q, nil", form.name, got.body, got.err, wantReply)
					}
					if sends := relay.Sent(); sends != 1 {
						t.Fatalf("the server had %d sends of the %s once the connection was back; want one", sends, form.name)
					}
				})
			}
		})
	}
}

type endedUnderTheAnswer struct {
	context.Context
	ended atomic.Bool
}

func (c *endedUnderTheAnswer) Err() error {
	if c.ended.Load() {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

func TestARequestTellsWhetherItsPublishWasTaken(t *testing.T) {
	t.Parallel()
	const subject = "unsent.request"
	is := func(target error) func(error) bool { return func(err error) bool { return errors.Is(err, target) } }
	tooLarge := func(err error) bool { return errors.As(err, new(*MessageTooLargeError)) }
	held := func(t *testing.T, client *Client, data []byte) error {
		_, err := client.requestGated(WithLockHeld(testwait.Context(t)), &nats.Msg{Subject: subject, Data: data})
		return err
	}
	for _, row := range []struct {
		name   string
		unsent bool
		ends   func(error) bool
		plays  func(*testing.T, *Client, *testnats.Proxy) error
	}{
		{name: "its window ended before it", unsent: true, ends: is(context.DeadlineExceeded), plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			ctx, cancel := context.WithDeadline(testwait.Context(t), time.Now().Add(-time.Second))
			defer cancel()
			_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: subject})
			return err
		}},
		{name: "its connection is down", unsent: true, ends: is(ErrRequestLostWithConnection), plays: func(t *testing.T, client *Client, proxy *testnats.Proxy) error {
			proxy.Cut()
			testwait.Until(t, "the client to see its connection down", func() (bool, bool) {
				down := !client.Connection().IsConnected()
				return down, down
			})
			return held(t, client, nil)
		}},
		{name: "its message is past the server's limit", unsent: true, ends: tooLarge, plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			return held(t, client, make([]byte, client.Connection().MaxPayload()+1))
		}},
		{name: "the cutover marker is unread", unsent: true, ends: is(ErrMarkerUnread), plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			client.marker.Store(&markerGate{})
			return held(t, client, nil)
		}},
		{name: "nobody serves its subject, and its connection goes with that answer", unsent: true, ends: is(nats.ErrNoResponders), plays: func(t *testing.T, client *Client, proxy *testnats.Proxy) error {
			conn := client.Connection()
			life := watchUnowned(conn).life
			drops := func() {
				if err := conn.Flush(); err != nil {
					t.Errorf("the plant did not take: the answer that nobody serves the subject = %v", err)
				}
				proxy.Cut()
				testwait.Until(t, "the request's connection to end", func() (bool, bool) {
					ended := !lifeCurrent(life)
					return ended, ended
				})
			}
			client.replyWaitBegins.Store(&drops)
			_, err := client.requestGated(WithLockHeld(testwait.Context(t)), &nats.Msg{Subject: "unsent.nobody"})
			return err
		}},
		{name: "nobody serves its subject, and its time ends with that answer", unsent: true, ends: is(nats.ErrNoResponders), plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			ctx := &endedUnderTheAnswer{Context: testwait.Context(t)}
			ends := func() {
				if err := client.Connection().Flush(); err != nil {
					t.Errorf("the plant did not take: the answer that nobody serves the subject = %v", err)
				}
				ctx.ended.Store(true)
			}
			client.replyWaitBegins.Store(&ends)
			_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: "unsent.nobody"})
			return err
		}},
		{name: "its second try is past the server's limit, after a first that went unanswered", ends: tooLarge, plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			type ownRequest struct{}
			ctx := context.WithValue(testwait.Context(t), ownRequest{}, true)
			request := &nats.Msg{Subject: subject, Header: nats.Header{}}
			sends := 0
			grows := func(requestCtx context.Context) {
				if requestCtx.Value(ownRequest{}) == nil {
					return
				}
				if sends++; sends == 2 {
					request.Header.Set("Envoy-Probe", strings.Repeat("x", int(client.Connection().MaxPayload())))
				}
			}
			client.beforeConfirmedPublish.Store(&grows)
			_, err := client.request(ctx, request, false, 50*time.Millisecond)
			return err
		}},
		{name: "its window ends with no answer", ends: is(context.DeadlineExceeded), plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 500*time.Millisecond)
			defer cancel()
			_, err := client.requestGated(WithLockHeld(ctx), &nats.Msg{Subject: subject})
			return err
		}},
		{name: "its connection drops before the answer", ends: is(ErrRequestLostWithConnection), plays: func(t *testing.T, client *Client, proxy *testnats.Proxy) error {
			cut := proxy.Cut
			client.replyWaitBegins.Store(&cut)
			return held(t, client, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			proxy := testnats.StartProxy(t, uri)
			client, err := Connect([]string{proxy.URL()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			responder, err := nats.Connect(uri)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(responder.Close)
			if _, err := responder.SubscribeSync(subject); err != nil {
				t.Fatal(err)
			}
			if err := responder.Flush(); err != nil {
				t.Fatal(err)
			}
			err = row.plays(t, client, proxy)
			if !row.ends(err) {
				t.Fatalf("the plant did not take: the request = %v", err)
			}
			if unsent := neverServed(err); unsent != row.unsent {
				t.Errorf("the request that ended with %q was never sent: %t, want %t", err, unsent, row.unsent)
			}
		})
	}
}

func TestAConfirmedRequestTakesItsRefusalAfterAnotherSubjectReplacesTheLastError(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	const other = "$JS.API.STREAM.INFO.envoy"
	for _, row := range []struct {
		name    string
		atFlush bool
		atReply bool
		ack     string
		inTurn  bool
	}{
		{name: "own refusal before another subject at flush", atFlush: true},
		{name: "unrelated refusal alone with an answered request", ack: "answer"},
		{name: "own refusal during the reply wait after another subject", atReply: true},
		{name: "own refusal of a search in turn before another subject at flush", atFlush: true, inTurn: true},
		{name: "own refusal of a search in turn during the reply wait after another subject", atReply: true, inTurn: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			denied := []string{other}
			if row.atFlush {
				denied = []string{subject, other}
			}
			conn := answeringServer(t, denied[0], row.ack, denied[1:]...)
			client := &Client{Conn: conn}
			recorded := make(chan struct{})
			var recordOnce sync.Once
			var own error
			conn.SetErrorHandler(func(conn *nats.Conn, _ *nats.Subscription, err error) {
				refused, ok := RefusedPublishSubject(err)
				if !ok {
					return
				}
				if refused == subject {
					own = err
					return
				}
				if refused == other {
					recordOnce.Do(func() {
						if own != nil {
							hearPublishRefusal(conn, own)
						}
						hearPublishRefusal(conn, err)
						close(recorded)
					})
				}
			})
			if row.atReply {
				beforeReply := func() {
					testwait.Receive(t, "the unrelated refusal to reach the pending request", recorded)
					hearPublishRefusal(conn, fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
				}
				client.replyWaitBegins.Store(&beforeReply)
			}
			ctx, cancel := clock.WithShownDeadline(t.Context())
			defer cancel()
			type answer struct {
				reply *nats.Msg
				err   error
			}
			answers := make(chan answer, 1)
			var try readTry
			if row.inTurn {
				try.turn = make(chan struct{}, 1)
			}
			go func() {
				reply, err := client.requestRead(ctx, subject, nil, try)
				answers <- answer{reply, err}
			}()
			got := testwait.Receive(t, "the request's answer without its caller ending", answers)
			testwait.Receive(t, "both subject refusals to reach the client", recorded)
			if refused, ok := RefusedPublishSubject(conn.LastError()); !ok || refused != other {
				t.Fatalf("the connection's last refusal = %v, want %s", conn.LastError(), other)
			}
			if row.atFlush || row.atReply {
				if !errors.Is(got.err, ErrPublishUncertain) || errors.Is(got.err, ErrPublishDenied) || errors.Is(got.err, nats.ErrPermissionViolation) ||
					!strings.Contains(got.err.Error(), subject) || strings.Contains(got.err.Error(), other) {
					t.Fatalf("the request answered %v, want ErrPublishUncertain naming only the refusal of %s, and not matching nats.ErrPermissionViolation", got.err, subject)
				}
			} else if got.err != nil || got.reply == nil || string(got.reply.Data) != "answer" {
				t.Fatalf("the request beside another subject's refusal answered %v, %v, want its server reply", got.reply, got.err)
			}
			if err := ctx.Err(); err != nil {
				t.Fatalf("the caller ended before the request answered: %v", err)
			}
			if row.inTurn {
				testwait.Eventually(t, "the refused search to give its turn back", func() bool { return len(try.turn) == 0 })
			}
		})
	}
}

func permissionsViolationOf(subject string) error {
	return fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
}

func requireUncertainBesideLoss(t *testing.T, what string, err, loss error) {
	t.Helper()
	if !errors.Is(err, ErrPublishUncertain) || !errors.Is(err, loss) || errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrUnsent) || RequestUnsent(err) {
		t.Fatalf("%s answered %v, want ErrPublishUncertain beside %v: the refusal it heard can be another send's, and the stream may hold it", what, err, loss)
	}
}

type failedAcknowledgement struct {
	nats.PubAckFuture
	failed <-chan error
}

func (f failedAcknowledgement) Err() <-chan error { return f.failed }

func TestAWindowPublishThatHeardARefusalStaysUncertainWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	w, proxy := pinnedThroughProxy(t)
	item := internalBatchItems()[0]
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	ended := t.Context()
	waiting, settled := make(chan nats.PubAckFuture, 1), make(chan nats.PubAckFuture, 1)
	wait := func(future nats.PubAckFuture) nats.PubAckFuture {
		waiting <- future
		select {
		case future = <-settled:
		case <-ended.Done():
		}
		return future
	}
	w.acknowledgementWait.Store(&wait)
	answer := w.PublishAsync(item)
	future := testwait.Receive(t, "the publish's wait for its acknowledgement to begin", waiting)
	testwait.Receive(t, "the stream's acknowledgement of the publish to be held", held.Held())
	hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic))
	loseConnection(t, w, proxy)
	failure := testwait.Receive(t, "nats.go to fail the publish at the loss", future.Err())
	if !errors.Is(failure, nats.ErrDisconnected) {
		t.Fatalf("control: nats.go failed the publish lost with its connection with %v, want nats.ErrDisconnected", failure)
	}
	failed := make(chan error, 1)
	failed <- failure
	settled <- failedAcknowledgement{PubAckFuture: future, failed: failed}
	err := testwait.Receive(t, "the publish's answer", answer)
	requireUncertainBesideLoss(t, "a window publish that heard a refusal of its subject and then lost its connection", err, ErrUnavailable)
}

func TestAWindowPublishThatHeardARefusalTakesTheServersNoResponderAnswerWithoutARepeat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		failure error
		repeats bool
	}{
		{"the server's no-responder answer", nats.ErrNoResponders, false},
		{"a wait that ran out, which is no answer", nats.ErrAsyncPublishTimeout, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, proxy := pinnedThroughProxy(t)
			item := internalBatchItems()[0]
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			var dials atomic.Int32
			dialed := func(context.Context) { dials.Add(1) }
			w.client.definiteDialIn.Store(&dialed)
			ended := t.Context()
			waiting, settled := make(chan nats.PubAckFuture, 1), make(chan nats.PubAckFuture, 1)
			wait := func(future nats.PubAckFuture) nats.PubAckFuture {
				waiting <- future
				select {
				case future = <-settled:
				case <-ended.Done():
				}
				return future
			}
			w.acknowledgementWait.Store(&wait)
			answer := w.PublishAsync(item)
			future := testwait.Receive(t, "the publish's wait for its acknowledgement to begin", waiting)
			testwait.Receive(t, "the stream's acknowledgement of the publish to be held", held.Held())
			hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic))
			failed := make(chan error, 1)
			failed <- row.failure
			settled <- failedAcknowledgement{PubAckFuture: future, failed: failed}
			err := testwait.Receive(t, "the publish's answer", answer)
			if repeated := dials.Load() > 0; repeated != row.repeats {
				t.Fatalf("a window publish that heard a refusal of its subject and then failed with %v opened %d connections of its own for a repeat, want a repeat: %t", row.failure, dials.Load(), row.repeats)
			}
			if !row.repeats && (!errors.Is(err, nats.ErrNoResponders) || !errors.Is(err, ErrNotAcknowledged) || errors.Is(err, ErrPublishUncertain)) {
				t.Fatalf("a window publish that heard a refusal of its subject and then got the server's no-responder answer = %v, want ErrNotAcknowledged beside that answer, which is the publish's own", err)
			}
		})
	}
}

func TestAWindowPublishTakesTheServersAnswerQueuedBeforeItsConnectionWasLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer error
		want   error
	}{
		{"a refusal of Nats-Expected-Stream", &nats.APIError{Code: 400, ErrorCode: 10060, Description: "expected stream does not match"}, ErrNotAcknowledged},
		{"the server's no-responder answer", nats.ErrNoResponders, ErrNotAcknowledged},
		{"a full stream's refusal", &nats.APIError{Code: 503, ErrorCode: jsStreamStoreFailed, Description: maxBytesExceeded}, ErrStreamFull},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, proxy := pinnedThroughProxy(t)
			item := internalBatchItems()[0]
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			ended := t.Context()
			waiting, settled := make(chan nats.PubAckFuture, 1), make(chan nats.PubAckFuture, 1)
			wait := func(future nats.PubAckFuture) nats.PubAckFuture {
				waiting <- future
				select {
				case future = <-settled:
				case <-ended.Done():
				}
				return future
			}
			w.acknowledgementWait.Store(&wait)
			answer := w.PublishAsync(item)
			future := testwait.Receive(t, "the publish's wait for its acknowledgement to begin", waiting)
			testwait.Receive(t, "the stream's acknowledgement of the publish to be held", held.Held())
			answered := make(chan error, 1)
			answered <- row.answer
			loseConnection(t, w, proxy)
			settled <- failedAcknowledgement{PubAckFuture: future, failed: answered}
			err := testwait.Receive(t, "the publish's answer", answer)
			if !errors.Is(err, row.want) || !errors.Is(err, row.answer) || errors.Is(err, ErrUnavailable) {
				t.Fatalf("a window publish whose answer from the server, %s, was queued before its connection was lost answered %v, want %v beside that answer, not ErrUnavailable", row.name, err, row.want)
			}
		})
	}
}

func TestAWindowRequestThatHeardARefusalStaysUncertainWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	flushHeld := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(flushHeld) }))
	w, proxy := pinnedThroughProxy(t, WithBeforeRequestFlush(func() { <-flushHeld }))
	item := internalBatchItems()[0]
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	ended := t.Context()
	waiting, lost := make(chan struct{}), make(chan struct{})
	begins := func(<-chan *nats.Msg) {
		close(waiting)
		select {
		case <-lost:
		case <-ended.Done():
		}
	}
	w.requestWaitBegins.Store(&begins)
	answer := w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item)})
	testwait.Receive(t, "the request's wait for its answer to begin", waiting)
	testwait.Receive(t, "the stream's acknowledgement of the request to be held", held.Held())
	hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic))
	loseConnection(t, w, proxy)
	close(lost)
	err := testwait.Receive(t, "the request's answer", answer)
	requireUncertainBesideLoss(t, "a window request that heard a refusal of its subject and then lost its connection", err, ErrUnavailable)
	if errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("a window request whose connection was lost answered %v, want no ErrNotAcknowledged: that is a silence on a current connection", err)
	}
}

func TestAForwardThatHeardARefusalStaysUncertainWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	p := startRefusedStoredPublisher(t, "")
	pending, err := p.client.StartRequestStoredTo(p.subject, p.item(), "heard-then-lost", time.Hour, Keep{})
	if err != nil {
		t.Fatalf("control: the forward the grant refuses answered %v at its send, want it pending", err)
	}
	if pending.sent.uncertain() == nil {
		t.Fatal("control: the forward heard no refusal of its subject while it was open")
	}
	p.hold.Cut()
	testwait.Until(t, "the forward's connection to be lost", func() (bool, bool) {
		up := lifeCurrent(pending.watch.life)
		return up, !up
	})
	bound := func(bounded context.Context) {
		testwait.Receive(t, "the loss to end the forward's wait", bounded.Done())
	}
	p.client.forwardWaitBound.Store(&bound)
	_, err = pending.Wait()
	requireUncertainBesideLoss(t, "a forward that heard a refusal of its subject and then lost its connection", err, ErrRequestLostWithConnection)
}

func TestAForwardThatHeardARefusalBeforeItsFlushWasAnsweredStaysUncertainWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	p := startRefusedStoredPublisher(t, "")
	held := p.hold.HoldFlush(p.subject)
	var sent atomic.Pointer[openPublish]
	begins := func(requestCtx context.Context) { sent.Store(openPublishIn(requestCtx)) }
	p.client.beforeConfirmedPublish.Store(&begins)
	started := make(chan error, 1)
	go func() {
		_, err := p.client.StartRequestStoredTo(p.subject, p.item(), "heard-then-lost-at-its-flush", time.Hour, Keep{})
		started <- err
	}()
	testwait.Receive(t, "the answer to the forward's flush to be held", held.Withheld())
	testwait.Until(t, "the forward to hear the refusal of its subject", func() (struct{}, bool) {
		return struct{}{}, sent.Load().uncertain() != nil
	})
	p.hold.Cut()
	err := testwait.Receive(t, "the forward's start to answer", started)
	requireUncertainBesideLoss(t, "a forward that heard a refusal of its subject while its flush waited and then lost its connection", err, ErrRequestLostWithConnection)
}

func TestAWindowRequestThatHadANoResponderAnswerWaitsOutAHeardRefusalWithoutARepeat(t *testing.T) {
	t.Parallel()
	expired := make(chan struct{}, 1)
	waits := make(chan struct{}, 16)
	flushReleased := make(chan struct{})
	releaseFlush := sync.OnceFunc(func() { close(flushReleased) })
	w, proxy := pinnedThroughProxy(t,
		WithRequestExpiry(func(time.Time) (<-chan struct{}, func()) { return expired, nil }),
		WithBeforeRequestFlush(func() { <-flushReleased }),
		WithBeforeRequestWait(func(<-chan struct{}) { waits <- struct{}{} }),
	)
	t.Cleanup(releaseFlush)
	item := internalBatchItems()[0]
	held := proxy.WithholdPublishAck(Stream, 1)
	defer held.Release()
	if _, err := w.conn.Subscribe(item.Topic, func(msg *nats.Msg) {
		_ = msg.RespondMsg(&nats.Msg{Header: nats.Header{"Status": []string{"503"}}})
	}); err != nil {
		t.Fatalf("subscribe %s: %v", item.Topic, err)
	}
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", item.Topic, err)
	}
	dials := make(chan struct{}, 8)
	dialIn := func(context.Context) { dials <- struct{}{} }
	w.client.definiteDialIn.Store(&dialIn)
	waiting := make(chan (<-chan *nats.Msg), 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	begins := func(replies <-chan *nats.Msg) {
		waiting <- replies
		<-released
	}
	w.requestWaitBegins.Store(&begins)
	answer := w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: time.Hour})
	replies := testwait.Receive(t, "the request's wait for its answer to begin", waiting)
	testwait.Receive(t, "the stream's acknowledgement of the request to be held", held.Held())
	for giveUp := time.Now().Add(10 * time.Second); len(replies) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(giveUp) {
			t.Fatal("the 503 answer to the request never reached its inbox")
		}
	}
	waitsAgain := func(after string) {
		t.Helper()
		select {
		case <-waits:
		case err := <-answer:
			t.Fatalf("a window request that had a 503 answer ended %s with %v, want it to wait for its expiry and send nothing again", after, err)
		case <-dials:
			t.Fatalf("a window request that had a 503 answer dialed a connection to send again %s, want it to wait for its expiry and send nothing again", after)
		case <-testwait.Context(t).Done():
			t.Fatalf("a window request that had a 503 answer did not wait again %s", after)
		}
	}
	release()
	waitsAgain("as its wait began")
	waitsAgain("after it read the 503 answer")
	hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic))
	waitsAgain("after it heard a refusal of its subject")
	releaseFlush()
	waitsAgain("after its flush")
	expired <- struct{}{}
	err := testwait.Receive(t, "the request's answer", answer)
	if !errors.Is(err, ErrNotAcknowledged) || errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a window request that had a 503 answer and heard a refusal of its subject answered %v at its expiry, want ErrNotAcknowledged without ErrPublishUncertain or ErrPublishDenied: the refusal was another send's", err)
	}
	if len(dials) != 0 {
		t.Fatalf("a window request that had a 503 answer dialed %d connections to send again, want none", len(dials))
	}
}
