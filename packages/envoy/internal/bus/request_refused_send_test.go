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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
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
			if err := client.deniedPublish(other, time.Time{}); !errors.Is(err, ErrPublishDenied) {
				t.Fatalf("the other subject's recorded refusal = %v, want it left for its own request", err)
			}
		})
	}
}

func TestALateRecordOfARefusalTheFlushReportedAnswersNoRequestSentAfterIt(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	server := startRefusingServer(t, refusingOnly(subject), false)
	conn, refusals := server.connect(t)
	client := &Client{Conn: conn}

	_, err := client.requestConfirmed(testwait.Context(t), subject, nil)
	first := testwait.Receive(t, "the first request's refusal at the connection's error handler", refusals)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, first) {
		t.Fatalf("the first request answered %v, want its own refusal %v from its flush", err, first)
	}
	later := time.Now()
	client.onAsyncError(conn, first)
	requireNoLateRecord(t, client, conn, subject, later)
}

func TestARefusalReportedBeforeTheReconnectCallbackAnswersNoLaterRequest(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	server := startRefusingServer(t, refusingOnly(subject), true)
	reconnected := make(chan struct{}, 1)
	conn, refusals := server.connect(t, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
		nats.ReconnectHandler(func(*nats.Conn) {
			select {
			case reconnected <- struct{}{}:
			default:
			}
		}))
	client := &Client{Conn: conn}
	testwait.Receive(t, "nats.go to reconnect once the server dropped its first connection", reconnected)
	if reconnects := conn.Stats().Reconnects; reconnects != 1 {
		t.Fatalf("reconnects = %d, want 1: the request runs on the transport after the reconnect", reconnects)
	}

	_, err := client.requestConfirmed(testwait.Context(t), subject, nil)
	own := testwait.Receive(t, "the request's refusal at the connection's error handler", refusals)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, own) {
		t.Fatalf("the request on the reconnected transport answered %v, want its own refusal %v from its flush", err, own)
	}
	later := time.Now()
	client.countConnectionEvent(conn)
	client.onAsyncError(conn, own)
	requireNoLateRecord(t, client, conn, subject, later)
}

func TestARequestWhoseFlushReportedItsRefusalAnswersWhileTheClientLockIsHeld(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	server := startRefusingServer(t, refusingOnly(subject), false)
	conn, _ := server.connect(t)
	client := &Client{Conn: conn}
	locked := make(chan struct{})
	unlock := make(chan struct{})
	t.Cleanup(func() { close(unlock) })
	var once sync.Once
	hold := func(context.Context) {
		once.Do(func() {
			go func() {
				client.mu.Lock()
				defer client.mu.Unlock()
				close(locked)
				<-unlock
			}()
			<-locked
		})
	}
	client.beforeConfirmedPublish.Store(&hold)
	ctx, cancel := context.WithTimeout(testwait.Context(t), heldCallWindow)
	defer cancel()

	answered := runCall(func() (*nats.Msg, error) { return client.requestConfirmed(ctx, subject, nil) })
	select {
	case <-answered.done:
	case <-ctx.Done():
		t.Fatalf("a request whose flush reported its refusal did not answer within its %s deadline while another goroutine held the client's lock, as ResendRefusedCore holds it across a stalled write",
			heldCallWindow)
	}
	if !errors.Is(answered.err, ErrPublishDenied) {
		t.Fatalf("the request answered %v, want its own refusal from its flush", answered.err)
	}
	if client.mu.TryLock() {
		client.mu.Unlock()
		t.Fatal("control: the client's lock was free when the request answered, so the request met no held lock and this row holds nothing")
	}
}

func TestRefusalsOfManyOtherSubjectsLeaveALateRefusalAnsweringNoLaterRequest(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	others := publishDenialDepth + 44
	server := startRefusingServer(t, func(string) bool { return true }, false)
	conn, refusals := server.connect(t)
	client := &Client{Conn: conn}
	ctx := testwait.Context(t)

	_, err := client.requestConfirmed(ctx, subject, nil)
	own := testwait.Receive(t, "the first request's refusal at the connection's error handler", refusals)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, own) {
		t.Fatalf("the first request answered %v, want its own refusal %v from its flush", err, own)
	}
	for i := range others {
		other := fmt.Sprintf("$JS.API.CONSUMER.INFO.envoy.other-%d", i)
		if _, err := client.requestConfirmed(ctx, other, nil); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the request to %s answered %v, want its own refusal from its flush", other, err)
		}
	}
	if published := server.published(); published != others+1 {
		t.Fatalf("the server read %d publishes, want %d: each request on its own subject", published, others+1)
	}
	later := time.Now()
	client.onAsyncError(conn, own)
	requireNoLateRecord(t, client, conn, subject, later)
}

func TestTwoConfirmedRequestsOfOneDeniedSubjectEachPublishAndTakeTheirOwnRefusal(t *testing.T) {
	t.Parallel()
	const subject = "$JS.API.CONSUMER.LIST.envoy"
	server := startRefusingServer(t, refusingOnly(subject), false)
	conn, refusals := server.connect(t)
	client := &Client{Conn: conn}
	paused := make(chan context.Context, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSecond := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSecond)
	var held atomic.Bool
	hold := func(requestCtx context.Context) {
		if !held.CompareAndSwap(false, true) {
			return
		}
		paused <- requestCtx
		select {
		case <-release:
		case <-requestCtx.Done():
		}
	}
	client.beforeConfirmedPublish.Store(&hold)
	ctx := testwait.Context(t)

	second := runCall(func() (*nats.Msg, error) { return client.requestConfirmed(ctx, subject, nil) })
	secondCtx := testwait.Receive(t, "the second request to stop before its publish", paused)
	_, err := client.requestConfirmed(ctx, subject, nil)
	first := testwait.Receive(t, "the first request's refusal at the connection's error handler", refusals)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, first) {
		t.Fatalf("the first request answered %v, want its own refusal %v from its flush", err, first)
	}
	client.onAsyncError(conn, first)
	testwait.Until(t, "the record of the first request's refusal to be taken, or to have formed none", func() (bool, bool) {
		return true, secondCtx.Err() != nil || client.recordedDenials(subject, time.Time{}) == 0
	})
	releaseSecond()
	_, err = second.await(t, "the second request's answer")

	if errors.Is(err, first) {
		t.Fatalf("the second request, stopped before its publish, answered %v, the first request's refusal", err)
	}
	if published := server.published(); published != 2 {
		t.Fatalf("the server read %d publishes of %s, want 2: each request's own", published, subject)
	}
	own := testwait.Receive(t, "the second request's refusal at the connection's error handler", refusals)
	if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, own) {
		t.Fatalf("the second request answered %v, want its own refusal %v", err, own)
	}
}

type pausedBeforePublish struct{}

func TestAnAsyncSendKeepsItsRefusalWhileConfirmedRequestsOfItsSubjectWait(t *testing.T) {
	t.Parallel()
	const subject = "notifications.dispatch.issue.ACME-11.message.created"
	const waiting = 8
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>")
	relay := testnats.StartUnansweredRelayOn(t, grant.URL, subject)
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect as the user whose grant denies %s: %v", subject, err)
	}
	t.Cleanup(client.Close)
	paused := make(chan struct{}, waiting)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseAll)
	hold := func(requestCtx context.Context) {
		if requestCtx.Value(pausedBeforePublish{}) == nil {
			return
		}
		paused <- struct{}{}
		select {
		case <-release:
		case <-requestCtx.Done():
		}
	}
	client.beforeConfirmedPublish.Store(&hold)
	t.Cleanup(func() { client.beforeConfirmedPublish.Store(nil) })
	ctx := context.WithValue(testwait.Context(t), pausedBeforePublish{}, true)

	requests := make([]*running[*nats.Msg], waiting)
	for i := range requests {
		requests[i] = runCall(func() (*nats.Msg, error) { return client.requestConfirmed(ctx, subject, []byte("{}")) })
	}
	for range waiting {
		testwait.Receive(t, "each confirmed request to stop before its publish", paused)
	}
	envelope := contracts.Envelope{
		EventID:       "evt-async-beside-confirmed",
		Source:        "dispatch",
		SourceEventID: "source-async-beside-confirmed",
		Topic:         subject,
		DedupeKey:     "dedupe-async-beside-confirmed",
		IssuedAt:      contracts.NowMillis(),
	}
	err = testwait.Receive(t, "the async send's answer", client.WindowUntil(nil).PublishAsync(envelope))
	if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrNotAcknowledged) {
		t.Fatalf("the async send the server refused answered %v, want its own refusal: a confirmed request waiting to publish took it", err)
	}
	releaseAll()
	for i, request := range requests {
		if _, err := request.await(t, "each confirmed request's answer"); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("confirmed request %d answered %v, want its own refusal", i, err)
		}
	}
	if sent := relay.Sent(); sent != waiting+1 {
		t.Fatalf("the relay carried %d publishes of %s, want %d: the async send's and each confirmed request's own", sent, subject, waiting+1)
	}
}

func requireNoLateRecord(t *testing.T, client *Client, conn *nats.Conn, subject string, later time.Time) {
	t.Helper()
	if denial := client.deniedPublish(subject, later); denial != nil {
		t.Fatalf("a request sent after the refusal of %s was reported took it from its late record: %v", subject, denial)
	}
	unsent := fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)
	client.onAsyncError(conn, unsent)
	if denial := client.deniedPublish(subject, later); !errors.Is(denial, unsent) {
		t.Fatalf("control: a refusal of %s that answers no publish of the client's = %v in the record, want %v, so the record shows no late refusal here", subject, denial, unsent)
	}
}

type refusingServer struct {
	url     string
	refuses func(subject string) bool
	mu      sync.Mutex
	reads   int
}

func refusingOnly(subject string) func(string) bool {
	return func(published string) bool { return published == subject }
}

func startRefusingServer(t *testing.T, refuses func(subject string) bool, dropFirst bool) *refusingServer {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	server := &refusingServer{url: "nats://" + listener.Addr().String(), refuses: refuses}
	go func() {
		for first := true; ; first = false {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go server.serve(conn, first && dropFirst)
		}
	}()
	return server
}

func (s *refusingServer) serve(conn net.Conn, drop bool) {
	defer conn.Close()
	fmt.Fprintf(conn, "INFO {\"server_id\":\"fake\",\"version\":\"2.10.29\",\"proto\":1,\"headers\":true,\"max_payload\":1048576}\r\n")
	lines := bufio.NewReader(conn)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) == 1 && fields[0] == "PING":
			fmt.Fprint(conn, "PONG\r\n")
			if drop {
				return
			}
		case len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB"):
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			if _, err := io.ReadFull(lines, make([]byte, size+len("\r\n"))); err != nil {
				return
			}
			s.mu.Lock()
			s.reads++
			s.mu.Unlock()
			if s.refuses(fields[1]) {
				fmt.Fprintf(conn, "-ERR 'Permissions Violation for Publish to %q'\r\n", fields[1])
			}
		}
	}
}

func (s *refusingServer) published() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *refusingServer) connect(t *testing.T, options ...nats.Option) (*nats.Conn, <-chan error) {
	t.Helper()
	refusals := make(chan error, 4*publishDenialDepth)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if _, ok := RefusedPublishSubject(err); !ok || !errors.Is(err, nats.ErrPermissionViolation) {
			return
		}
		select {
		case refusals <- err:
		default:
		}
	})
	conn, err := nats.Connect(s.url, append([]nats.Option{nats.MaxReconnects(0), handler}, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn, refusals
}
