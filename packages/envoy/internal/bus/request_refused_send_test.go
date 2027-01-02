//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
			name: "requestCore",
			call: func(ctx context.Context, client *Client, conn *nats.Conn, subject string, _ *atomic.Int64) (*nats.Msg, error) {
				return client.requestCore(ctx, subject, conn.NewInbox(), nats.Header{"Envoy-Probe": []string{"refused-send"}})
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

func TestARequestThatNobodyServesAnswersThatWhateverEndsWithIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plays func(*testing.T, *Client, *testnats.Proxy) error
	}{
		{name: "its connection goes with that answer", plays: func(t *testing.T, client *Client, proxy *testnats.Proxy) error {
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
			_, err := client.request(WithLockHeld(testwait.Context(t)), &nats.Msg{Subject: "unsent.nobody"}, 0)
			return err
		}},
		{name: "its time ends with that answer", plays: func(t *testing.T, client *Client, _ *testnats.Proxy) error {
			ctx := &endedUnderTheAnswer{Context: testwait.Context(t)}
			ends := func() {
				if err := client.Connection().Flush(); err != nil {
					t.Errorf("the plant did not take: the answer that nobody serves the subject = %v", err)
				}
				ctx.ended.Store(true)
			}
			client.replyWaitBegins.Store(&ends)
			_, err := client.request(WithLockHeld(ctx), &nats.Msg{Subject: "unsent.nobody"}, 0)
			return err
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
			if err := row.plays(t, client, proxy); !errors.Is(err, nats.ErrNoResponders) {
				t.Errorf("the request answered %v, want nats.ErrNoResponders", err)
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
							client.onAsyncError(conn, own)
						}
						client.onAsyncError(conn, err)
						close(recorded)
					})
				}
			})
			if row.atReply {
				beforeReply := func() {
					testwait.Receive(t, "the unrelated refusal to reach the pending request", recorded)
					client.onAsyncError(conn, fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject))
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
			if err := client.deniedPublish(other, time.Time{}); !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the other subject's recorded refusal = %v, want it left for its own request", err)
			}
			if row.inTurn {
				testwait.Eventually(t, "the refused search to give its turn back", func() bool { return len(try.turn) == 0 })
			}
		})
	}
}

func TestARequestIsSentWhileTheRefusalOfTheRequestBeforeItIsStillBeingReported(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	conn := answeringServer(t, subject, "")
	client := &Client{Conn: conn}
	reports := make(chan error, 2)
	conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { reports <- err })
	ctx, cancel := clock.WithShownDeadline(t.Context())
	defer cancel()
	refused := func(which string) uint64 {
		t.Helper()
		before := conn.Stats().OutMsgs
		if _, err := client.requestConfirmed(ctx, subject, nil); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the %s request answered %v, want the server's refusal", which, err)
		}
		return conn.Stats().OutMsgs - before
	}
	if sent := refused("first"); sent != 1 {
		t.Fatalf("the first request sent %d messages, want 1", sent)
	}
	first := testwait.Receive(t, "nats.go to report the first request's refusal", reports)
	reportFirst := func(requestCtx context.Context) {
		begun := time.Now()
		client.onAsyncError(conn, first)
		client.mu.Lock()
		older := slices.ContainsFunc(client.deniedPublishes[subject], func(denial publishViolation) bool { return denial.at.Before(begun) })
		client.mu.Unlock()
		if !older {
			<-requestCtx.Done()
		}
	}
	client.beforeConfirmedPublish.Store(&reportFirst)
	if sent := refused("second"); sent != 1 {
		t.Fatalf("the second request sent %d messages, want 1: it took the refusal of the first, which that request had already answered with, as its own", sent)
	}
}

func TestARequestIsSentWhenTheRefusalBeforeItIsNotedAfterItsStart(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	conn := answeringServer(t, subject, "")
	client := &Client{Conn: conn}
	reports := make(chan error, 2)
	conn.SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { reports <- err })
	ctx, cancel := clock.WithShownDeadline(t.Context())
	defer cancel()
	if err := conn.Publish(subject, nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	earlier := testwait.Receive(t, "nats.go to report the refusal of the earlier send", reports)
	heardAt := client.heard.hear(conn, earlier)
	noteAndRecord := func(requestCtx context.Context) {
		begun := time.Now()
		client.noteDenialReadBeforeItsReport(&publishDenied{subject: subject, violation: earlier})
		client.recordPublishDenial(conn, earlier, heardAt)
		client.mu.Lock()
		older := slices.ContainsFunc(client.deniedPublishes[subject], func(denial publishViolation) bool { return denial.at.Before(begun) })
		client.mu.Unlock()
		if !older {
			<-requestCtx.Done()
		}
	}
	client.beforeConfirmedPublish.Store(&noteAndRecord)
	before := conn.Stats().OutMsgs
	if _, err := client.requestConfirmed(ctx, subject, nil); !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the request answered %v, want the server's refusal", err)
	}
	if sent := conn.Stats().OutMsgs - before; sent != 1 {
		t.Fatalf("the request sent %d messages, want 1: it took a refusal that the connection reported before its start as its own", sent)
	}
}
