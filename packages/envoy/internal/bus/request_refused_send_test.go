//go:build testhooks

package bus

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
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

func TestAConfirmedRequestTakesItsRefusalAfterAnotherSubjectReplacesTheLastError(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	const other = "$JS.API.STREAM.INFO.envoy"
	for _, row := range []struct {
		name    string
		atFlush bool
		atReply bool
		ack     string
	}{
		{name: "own refusal before another subject at flush", atFlush: true},
		{name: "unrelated refusal alone with an answered request", ack: "answer"},
		{name: "own refusal during the reply wait after another subject", atReply: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			denied := []string{other}
			if row.atFlush || row.atReply {
				denied = []string{subject, other}
			}
			conn := answeringServer(t, denied[0], row.ack, denied[1:]...)
			client := &Client{Conn: conn}
			recorded := make(chan struct{})
			var recordOnce sync.Once
			var heldMu sync.Mutex
			var own, held error
			deliver := func(conn *nats.Conn) {
				heldMu.Lock()
				defer heldMu.Unlock()
				recordOnce.Do(func() {
					if own != nil {
						client.onAsyncError(conn, own)
					}
					client.onAsyncError(conn, held)
					close(recorded)
				})
			}
			conn.SetErrorHandler(func(conn *nats.Conn, _ *nats.Subscription, err error) {
				refused, ok := RefusedPublishSubject(err)
				if !ok {
					return
				}
				heldMu.Lock()
				switch refused {
				case subject:
					own = err
				case other:
					held = err
				}
				heldMu.Unlock()
				if refused == other && !row.atReply {
					deliver(conn)
				}
			})
			if row.atReply {
				client.endConfirmDrainsAtOnce()
				beforeReply := func() {
					testwait.Until(t, "both subject refusals to reach the connection's error handler", func() (bool, bool) {
						heldMu.Lock()
						defer heldMu.Unlock()
						return true, own != nil && held != nil
					})
					deliver(conn)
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
			go func() {
				reply, err := client.requestConfirmed(ctx, subject, nil)
				answers <- answer{reply, err}
			}()
			got := testwait.Receive(t, "the request's answer without its caller ending", answers)
			testwait.Receive(t, "both subject refusals to reach the client", recorded)
			if refused, ok := RefusedPublishSubject(conn.LastError()); !ok || refused != other {
				t.Fatalf("the connection's last refusal = %v, want %s", conn.LastError(), other)
			}
			if row.atFlush || row.atReply {
				if !errors.Is(got.err, ErrPublishDenied) || !errors.Is(got.err, nats.ErrPermissionViolation) ||
					!strings.Contains(got.err.Error(), subject) || strings.Contains(got.err.Error(), other) {
					t.Fatalf("the request answered %v, want only the refusal of %s", got.err, subject)
				}
			} else if got.err != nil || got.reply == nil || string(got.reply.Data) != "answer" {
				t.Fatalf("the request beside another subject's refusal answered %v, %v, want its server reply", got.reply, got.err)
			}
			if err := ctx.Err(); err != nil {
				t.Fatalf("the caller ended before the request answered: %v", err)
			}
		})
	}
}

const refusedSubject = "$JS.API.CONSUMER.LIST.envoy"

func TestALateRefusalGoesToTheRequestThatDrewItAndNotToOneSentAfterIt(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	client, conn, refusals := peerClient(t, peer, false)
	ctx := rowWait(t)

	peer.hold()
	first := runCall(func() (*nats.Msg, error) { return client.requestConfirmed(ctx, refusedSubject, nil) })
	peer.next(t, "the first request's publish", "PUB", refusedSubject)
	peer.next(t, "the first request's flush", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()
	own := testwait.Receive(t, "the first request's refusal at the connection's error handler", refusals)

	second := runCall(func() (*nats.Msg, error) {
		return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(ctx, conn, refusedSubject) })
	})
	frame := peer.next(t, "the second request's publish", "PUB", refusedSubject)
	client.onAsyncError(conn, own)
	peer.answer(t, frame, "answer")

	if reply, err := second.await(t, "the second request's answer"); err != nil || reply == nil || string(reply.Data) != "answer" {
		t.Fatalf("a request sent after the first request's refusal reached the connection answered %v, %v; want its own server reply, not the first request's late refusal", reply, err)
	}
	if _, err := first.await(t, "the first request's answer"); !errors.Is(err, ErrPublishDenied) || !errors.Is(err, own) {
		t.Fatalf("the first request, the only one on the wire when the server refused it, answered %v; want its own refusal %v", err, own)
	}
}

func TestTwoConfirmedPublishesOnTheWireAtOneRefusalAreEachUncertain(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	client, conn, _ := peerClient(t, peer, true)
	ctx := rowWait(t)
	publish := func() (struct{}, error) {
		return struct{}{}, client.publishConfirmed(ctx, conn, &nats.Msg{Subject: refusedSubject, Data: []byte("{}")}, conn.PublishMsg)
	}

	peer.hold()
	first := runCall(publish)
	peer.next(t, "the first publish", "PUB", refusedSubject)
	peer.next(t, "the first publish's flush", "PING", "")
	second := runCall(publish)
	peer.next(t, "the second publish", "PUB", refusedSubject)
	peer.next(t, "the second publish's flush", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()

	_, firstErr := first.await(t, "the first publish's answer")
	_, secondErr := second.await(t, "the second publish's answer")
	if errors.Is(firstErr, ErrPublishDenied) {
		t.Fatalf("the first publish, which the server took, answered %v: the refusal it read is the second publish's", firstErr)
	}
	for _, sent := range []struct {
		name string
		err  error
	}{{"first", firstErr}, {"second", secondErr}} {
		requireUncertain(t, "the "+sent.name+" publish", sent.err)
	}
}

func TestTwoConfirmedPublishesOnAConnectionNoClientOwnsAtOneRefusalAreEachUncertain(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	conn, err := nats.Connect(peer.url, nats.MaxReconnects(-1), nats.ReconnectWait(time.Millisecond), nats.ReconnectJitter(0, 0))
	if err != nil {
		t.Fatalf("connect to the scripted peer: %v", err)
	}
	t.Cleanup(conn.Close)
	ctx := rowWait(t)
	var unowned *Client
	publish := func() (struct{}, error) {
		return struct{}{}, unowned.publishConfirmed(ctx, conn, &nats.Msg{Subject: refusedSubject, Data: []byte("{}")}, conn.PublishMsg)
	}

	peer.hold()
	first := runCall(publish)
	peer.next(t, "the first publish", "PUB", refusedSubject)
	peer.next(t, "the first publish's flush", "PING", "")
	second := runCall(publish)
	peer.next(t, "the second publish", "PUB", refusedSubject)
	peer.next(t, "the second publish's flush", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()
	_, firstErr := first.await(t, "the first publish's answer")
	_, secondErr := second.await(t, "the second publish's answer")
	requireUncertain(t, "the first publish on the connection no client owns", firstErr)
	requireUncertain(t, "the second publish on the connection no client owns", secondErr)

	peer.hold()
	alone := runCall(publish)
	peer.next(t, "the publish sent alone", "PUB", refusedSubject)
	peer.next(t, "the flush of the publish sent alone", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()
	if _, err := alone.await(t, "the answer of the publish sent alone"); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the publish sent alone on the connection no client owns answered %v; want ErrPublishDenied, since no other send could have drawn the refusal", err)
	}
}

func TestAnAcceptedRequestWaitingForItsReplyTakesNoRefusalOfAPublishSentAfterIt(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	client, conn, refusals := peerClient(t, peer, true)
	ctx := rowWait(t)

	first := runCall(func() (*nats.Msg, error) {
		return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(ctx, conn, refusedSubject) })
	})
	frame := peer.next(t, "the accepted request's publish", "PUB", refusedSubject)
	peer.hold()
	second := runCall(func() (struct{}, error) {
		return struct{}{}, client.publishConfirmed(ctx, conn, &nats.Msg{Subject: refusedSubject, Data: []byte("{}")}, conn.PublishMsg)
	})
	peer.next(t, "the refused publish", "PUB", refusedSubject)
	peer.next(t, "the refused publish's flush", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()
	_, secondErr := second.await(t, "the refused publish's answer")
	testwait.Receive(t, "the refusal to reach the client", refusals)
	peer.answer(t, frame, "answer")

	if reply, err := first.await(t, "the accepted request's answer"); err != nil || reply == nil || string(reply.Data) != "answer" {
		t.Fatalf("the request the server took answered %v, %v; want its server reply, not the refusal of the publish sent after it", reply, err)
	}
	requireUncertain(t, "the refused publish, beside a request that could have drawn the refusal", secondErr)
}

func TestARecordBasedRequestAndATrackedRequestOfOneSubjectTakeNoRefusalTheOtherCouldHaveDrawn(t *testing.T) {
	t.Parallel()
	t.Run("the tracked request is answered beside the record-based request's refusal", func(t *testing.T) {
		t.Parallel()
		peer := startWirePeer(t)
		client, conn, refusals := peerClient(t, peer, true)
		ctx := rowWait(t)
		unanswered, giveUp := context.WithCancel(ctx)
		defer giveUp()

		recordBased := runCall(func() (*nats.Msg, error) {
			return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(unanswered, conn, refusedSubject) })
		})
		peer.next(t, "the record-based request's publish", "PUB", refusedSubject)
		peer.hold()
		tracked := runCall(func() (*nats.Msg, error) { return client.requestConfirmed(ctx, refusedSubject, nil) })
		frame := peer.next(t, "the tracked request's publish", "PUB", refusedSubject)
		peer.next(t, "the tracked request's flush", "PING", "")
		peer.refuse(refusedSubject)
		peer.release()
		testwait.Receive(t, "the refusal to reach the client", refusals)
		peer.answer(t, frame, "answer")

		if reply, err := tracked.await(t, "the tracked request's answer"); err != nil || reply == nil || string(reply.Data) != "answer" {
			t.Fatalf("the tracked request the server took answered %v, %v; want its server reply, not the record-based request's refusal", reply, err)
		}
		giveUp()
		_, err := recordBased.await(t, "the record-based request's answer")
		requireUncertain(t, "the record-based request, beside a tracked request that could have drawn the refusal", err)
		if !errors.Is(err, nats.ErrTimeout) || !errors.Is(err, context.Canceled) {
			t.Fatalf("the record-based request that ran out answered %v; want it to keep the timeout it ended on beside the refusal", err)
		}
	})
	t.Run("an ended tracked request's late refusal reaches no newer record-based request", func(t *testing.T) {
		t.Parallel()
		peer := startWirePeer(t)
		client, conn, refusals := peerClient(t, peer, false)
		ctx := rowWait(t)
		expiring, expire := context.WithCancel(ctx)
		defer expire()

		peer.hold()
		tracked := runCall(func() (*nats.Msg, error) { return client.requestConfirmed(expiring, refusedSubject, nil) })
		peer.next(t, "the tracked request's publish", "PUB", refusedSubject)
		peer.next(t, "the tracked request's flush", "PING", "")
		peer.refuse(refusedSubject)
		peer.release()
		own := testwait.Receive(t, "the tracked request's refusal at the connection's error handler", refusals)
		expire()
		if _, err := tracked.await(t, "the tracked request's answer"); err == nil {
			t.Fatalf("the tracked request the server refused answered nil")
		}

		recordBased := runCall(func() (*nats.Msg, error) {
			return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(ctx, conn, refusedSubject) })
		})
		frame := peer.next(t, "the record-based request's publish", "PUB", refusedSubject)
		client.onAsyncError(conn, own)
		peer.answer(t, frame, "answer")
		if reply, err := recordBased.await(t, "the record-based request's answer"); err != nil || reply == nil || string(reply.Data) != "answer" {
			t.Fatalf("the record-based request sent after the tracked request ended answered %v, %v; want its server reply, not the ended request's late refusal", reply, err)
		}
	})
}

func TestARefusedReadStillWaitingOnItsLibraryCallTakesNoLaterRefusalOfItsSubject(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	client, conn, refusals := peerClient(t, peer, true)
	ctx := rowWait(t)
	held, release := context.WithCancel(ctx)
	defer release()
	read := func(wait context.Context) func() (*nats.Msg, error) {
		return func() (*nats.Msg, error) {
			return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(wait, conn, refusedSubject) })
		}
	}

	first := runCall(read(held))
	peer.next(t, "the first read's publish", "PUB", refusedSubject)
	peer.refuse(refusedSubject)
	testwait.Receive(t, "the first read's refusal to reach the client", refusals)
	if _, err := first.await(t, "the first read's answer"); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the first read, alone on the wire when the server refused it, answered %v; want ErrPublishDenied", err)
	}

	second := runCall(read(ctx))
	peer.next(t, "the second read's publish", "PUB", refusedSubject)
	peer.refuse(refusedSubject)
	if _, err := second.await(t, "the second read's answer"); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the second read answered %v; want ErrPublishDenied: the first read, refused and still waiting on its library call, sends nothing more and cannot have drawn this refusal", err)
	}
}

func TestARefusalOnABatchSubjectWhileTheBatchIsHeldStopsNoBatch(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>")
	client, err := ConnectOwningStream([]string{grant.URL}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect as the user whose grant denies the batch's subject: %v", err)
	}
	t.Cleanup(client.Close)
	setStreamAllowsBatches(t, client.Conn, true)
	items := internalBatchItems()[:3]
	subject := items[0].Topic
	conn := client.Connection()
	handled := make(chan struct{})
	var handledOnce sync.Once
	installed := conn.ErrorHandler()
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		if installed != nil {
			installed(nc, sub, err)
		}
		if refused, ok := RefusedPublishSubject(err); ok && refused == subject {
			handledOnce.Do(func() { close(handled) })
		}
	})

	w := client.WindowUntil(nil).(*window)
	batch := &heldBatch{reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(batch.end)
	w.newFastPublisher = func(jetstream.JetStream, ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
		return batch, nil
	}
	outcome := w.PublishBatchAsync(t.Context(), items).Outcome
	testwait.Receive(t, "the batch to hold at its first message", batch.reached)

	ctx := rowWait(t)
	published := client.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Data: []byte("{}")}, conn.PublishMsg)
	testwait.Receive(t, "the publish's refusal to reach the client", handled)
	batch.end()
	got := testwait.Receive(t, "the held batch's outcome", outcome)

	var stop *BatchStopError
	if !errors.As(got.Err, &stop) || errors.Is(stop.Cause, ErrPublishDenied) || !errors.Is(stop.Cause, errBatchHeld) {
		t.Fatalf("the batch, which wrote nothing to %s, ended %+v; want its own end %v, not the refusal of the publish beside it", subject, got, errBatchHeld)
	}
	requireUncertain(t, "the publish, beside a batch of its subject that could have drawn the refusal", published)
}

func TestARefusalHeldAcrossTwoReconnectsReachesNoRequestOnTheNewestConnection(t *testing.T) {
	t.Parallel()
	peer := startWirePeer(t)
	client, conn, refusals := peerClient(t, peer, false)
	ctx := rowWait(t)
	expiring, expire := context.WithCancel(ctx)
	defer expire()

	peer.hold()
	first := runCall(func() (struct{}, error) {
		return struct{}{}, client.publishConfirmed(expiring, conn, &nats.Msg{Subject: refusedSubject, Data: []byte("{}")}, conn.PublishMsg)
	})
	peer.next(t, "the first publish", "PUB", refusedSubject)
	peer.next(t, "the first publish's flush", "PING", "")
	peer.refuse(refusedSubject)
	peer.release()
	own := testwait.Receive(t, "the first publish's refusal at the connection's error handler", refusals)
	expire()
	first.await(t, "the first publish's answer")

	for want := uint64(1); want <= 2; want++ {
		peer.drop()
		testwait.Until(t, fmt.Sprintf("reconnect %d", want), func() (uint64, bool) {
			reconnects := conn.Stats().Reconnects
			return reconnects, reconnects >= want && conn.IsConnected()
		})
	}

	request := runCall(func() (*nats.Msg, error) {
		return refusedBy(client, []string{refusedSubject}, func() (*nats.Msg, error) { return heldRequest(ctx, conn, refusedSubject) })
	})
	frame := peer.next(t, "the request's publish on the newest connection", "PUB", refusedSubject)
	client.onAsyncError(conn, own)
	peer.answer(t, frame, "answer")
	if reply, err := request.await(t, "the request's answer"); err != nil || reply == nil || string(reply.Data) != "answer" {
		t.Fatalf("the request on the newest connection answered %v, %v; want its server reply, not the refusal of a publish on the first connection", reply, err)
	}
}

func requireUncertain(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrPublishUncertain) || !errors.Is(err, ErrPublishUnconfirmed) || errors.Is(err, ErrPublishDenied) ||
		!strings.Contains(err.Error(), "Permissions Violation for Publish to") {
		t.Fatalf("%s answered %v; want ErrPublishUncertain, matching ErrPublishUnconfirmed and not ErrPublishDenied, carrying the server's refusal", what, err)
	}
}

var errBatchHeld = errors.New("the test's held batch ended")

type heldBatch struct {
	reached chan struct{}
	release chan struct{}
	once    sync.Once
	ended   sync.Once
	closed  atomic.Bool
}

func (b *heldBatch) end() { b.ended.Do(func() { close(b.release) }) }

func (b *heldBatch) AddMsg(*nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error) {
	b.once.Do(func() { close(b.reached) })
	<-b.release
	return nil, errBatchHeld
}

func (b *heldBatch) CommitMsg(context.Context, *nats.Msg, ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error) {
	<-b.release
	return nil, errBatchHeld
}

func (b *heldBatch) Close(context.Context) (*jetstreamext.BatchAck, error) {
	b.closed.Store(true)
	return nil, errBatchHeld
}

func (b *heldBatch) IsClosed() bool { return b.closed.Load() }

func heldRequest(ctx context.Context, conn *nats.Conn, subject string) (*nats.Msg, error) {
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := conn.PublishRequest(subject, inbox, nil); err != nil {
		return nil, err
	}
	reply, err := replies.NextMsgWithContext(ctx)
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", nats.ErrTimeout, ctx.Err())
	}
	return reply, err
}

func peerClient(t *testing.T, peer *wirePeer, deliver bool) (*Client, *nats.Conn, <-chan error) {
	t.Helper()
	conn, err := nats.Connect(peer.url, nats.MaxReconnects(-1), nats.ReconnectWait(time.Millisecond), nats.ReconnectJitter(0, 0))
	if err != nil {
		t.Fatalf("connect to the scripted peer: %v", err)
	}
	t.Cleanup(conn.Close)
	client := &Client{Conn: conn}
	refusals := make(chan error, 16)
	conn.SetErrorHandler(func(nc *nats.Conn, _ *nats.Subscription, err error) {
		if _, ok := RefusedPublishSubject(err); !ok || !errors.Is(err, nats.ErrPermissionViolation) {
			return
		}
		if deliver {
			client.onAsyncError(nc, err)
		}
		refusals <- err
	})
	return client, conn, refusals
}

type wireFrame struct {
	op      string
	subject string
	reply   string
}

type wirePeer struct {
	url     string
	frames  chan wireFrame
	mu      sync.Mutex
	link    net.Conn
	sids    map[string]string
	holding bool
	held    int
}

func startWirePeer(t *testing.T) *wirePeer {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	peer := &wirePeer{url: "nats://" + listener.Addr().String(), frames: make(chan wireFrame, 64)}
	t.Cleanup(func() {
		listener.Close()
		peer.drop()
	})
	go func() {
		for {
			link, err := listener.Accept()
			if err != nil {
				return
			}
			peer.mu.Lock()
			peer.link, peer.sids, peer.held = link, map[string]string{}, 0
			peer.mu.Unlock()
			go peer.serve(link)
		}
	}()
	return peer
}

func (p *wirePeer) serve(link net.Conn) {
	defer link.Close()
	fmt.Fprint(link, "INFO {\"server_id\":\"fake\",\"version\":\"2.10.29\",\"proto\":1,\"headers\":true,\"max_payload\":1048576}\r\n")
	lines := bufio.NewReader(link)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "PING":
			p.mu.Lock()
			held := p.holding && p.link == link
			if held {
				p.held++
			} else {
				fmt.Fprint(link, "PONG\r\n")
			}
			p.mu.Unlock()
			if held {
				p.frames <- wireFrame{op: "PING"}
			}
		case "SUB":
			if len(fields) >= 3 {
				p.mu.Lock()
				if p.link == link {
					p.sids[fields[1]] = fields[len(fields)-1]
				}
				p.mu.Unlock()
			}
		case "PUB", "HPUB":
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			if _, err := io.ReadFull(lines, make([]byte, size+len("\r\n"))); err != nil {
				return
			}
			frame := wireFrame{op: "PUB", subject: fields[1]}
			if fields[0] == "PUB" && len(fields) == 4 || fields[0] == "HPUB" && len(fields) == 5 {
				frame.reply = fields[2]
			}
			p.frames <- frame
		}
	}
}

func (p *wirePeer) next(t *testing.T, what, op, subject string) wireFrame {
	t.Helper()
	for {
		frame := testwait.Receive(t, what, p.frames)
		if frame.op == op && frame.subject == subject {
			return frame
		}
	}
}

func (p *wirePeer) hold() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holding = true
}

func (p *wirePeer) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holding = false
	for ; p.held > 0; p.held-- {
		fmt.Fprint(p.link, "PONG\r\n")
	}
}

func (p *wirePeer) refuse(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.link, "-ERR 'Permissions Violation for Publish to %q'\r\n", subject)
}

func (p *wirePeer) answer(t *testing.T, frame wireFrame, data string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	sid, ok := p.sids[frame.reply]
	if !ok {
		t.Fatalf("the scripted peer holds no subscription of the reply subject %q", frame.reply)
	}
	fmt.Fprintf(p.link, "MSG %s %s %d\r\n%s\r\n", frame.reply, sid, len(data), data)
}

func (p *wirePeer) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.link != nil {
		p.link.Close()
	}
}
