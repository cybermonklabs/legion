package bus

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withBeforeRequestSend runs on a request's goroutine (requestConfirmed, RequestCore,
// RequestOnConnection, RequestOnConnectionWithoutWait). It runs after any default-policy
// connection wait (ensureConnWithContext) and after the connection watch is taken, before the
// send begins. RequestOnConnectionWithoutWait skips admission but retains the watch.
// Nothing outside a test sets it.
func withBeforeRequestSend(before func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeRequestSend = before })
}

// A request whose send nats.go refuses while it reconnects the connection waits for the connection
// and goes out once it is back, in each of the three request forms (requestConfirmed, RequestCore,
// RequestOnConnection), whether the call begins while the connection is already down or the
// connection drops between the wait for the connection (ensureConnWithContext) and the send.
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
					t.Cleanup(responder.Close)
					if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
						_ = msg.Respond([]byte(wantReply))
					}); err != nil {
						t.Fatalf("subscribe the direct responder on %s: %v", subject, err)
					}
					flushCtx, _ := clock.WithShownDeadline(testwait.Context(t))
					if err := responder.FlushWithContext(flushCtx); err != nil {
						t.Fatalf("flush the direct responder on %s: %v", subject, err)
					}

					ctx, cancel := context.WithCancel(flushCtx)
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
					t.Cleanup(func() { closeClient(t, client) })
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
