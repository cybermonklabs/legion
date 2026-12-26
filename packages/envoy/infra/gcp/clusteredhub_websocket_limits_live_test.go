//go:build natslive

package gcp_test

import (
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

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type websocketFailoverLimit int

const (
	websocketNoLimit websocketFailoverLimit = iota
	websocketDecisionLimit
	websocketCalloutReplyLimit
	websocketHandshakeLimit
	websocketConnectLimit
)

func TestClusteredNatsHubWebsocketFailoverDecisionBudget(t *testing.T) {
	t.Parallel()
	testClusteredNatsHubWebsocketReconnect(t, 0, 0, websocketDecisionLimit)
}

func TestClusteredNatsHubWebsocketFailoverCalloutReplyTimeout(t *testing.T) {
	t.Parallel()
	testClusteredNatsHubWebsocketReconnect(t, 0, 0, websocketCalloutReplyLimit)
}

func TestClusteredNatsHubWebsocketFailoverHandshakeTimeout(t *testing.T) {
	t.Parallel()
	testClusteredNatsHubWebsocketReconnect(t, 0, 0, websocketHandshakeLimit)
}

func TestClusteredNatsHubWebsocketFailoverConnectTimeout(t *testing.T) {
	t.Parallel()
	testClusteredNatsHubWebsocketReconnect(t, 0, 0, websocketConnectLimit)
}

type websocketLoadedLimits struct {
	auth, websocketAuth            float64
	handshake, ping, websocketPing time.Duration
}

func loadedWebsocketLimits(t *testing.T, opts *natsserver.Options) websocketLoadedLimits {
	t.Helper()
	require.Nil(t, opts.TLSConfig, "the stalled and patient hubs must have no TCP TLS configuration")
	return websocketLoadedLimits{opts.AuthTimeout, opts.Websocket.AuthTimeout, opts.Websocket.HandshakeTimeout, opts.PingInterval, opts.Websocket.PingInterval}
}

func patientWebsocketOptions(t *testing.T, stalled websocketLoadedLimits, kept websocketFailoverLimit) func(*natsserver.Options) {
	t.Helper()
	return func(opts *natsserver.Options) {
		loaded := loadedWebsocketLimits(t, opts)
		require.Equal(t, stalled.auth, loaded.auth, "patient hub loaded a different AuthTimeout from the stalled hub")
		require.Equal(t, stalled.websocketAuth, loaded.websocketAuth, "patient hub loaded a different Websocket.AuthTimeout from the stalled hub")
		require.Equal(t, stalled.handshake, loaded.handshake, "patient hub loaded a different Websocket.HandshakeTimeout from the stalled hub")
		require.Equal(t, stalled.ping, loaded.ping, "patient hub loaded a different PingInterval from the stalled hub")
		require.Equal(t, stalled.websocketPing, loaded.websocketPing, "patient hub loaded a different Websocket.PingInterval from the stalled hub")
		left := testwait.UntilGiveUp(t)
		require.Positive(t, left, "the test gave up before its patient hub could start")
		if kept != websocketCalloutReplyLimit && kept != websocketConnectLimit {
			opts.AuthTimeout = left.Seconds()
		}
		if kept != websocketConnectLimit {
			opts.Websocket.AuthTimeout = left.Seconds()
		}
		if kept != websocketHandshakeLimit {
			opts.Websocket.HandshakeTimeout = left
		}
		opts.PingInterval = left
		opts.Websocket.PingInterval = left
	}
}

type websocketRetryErrors struct {
	sync.Mutex
	attempts, asynchronous []error
}

type websocketHeldIntrospection struct {
	request natscallout.Request
	ctx     context.Context
}

type websocketLimitLog struct {
	serverErrors
	debug testwait.Stream[string]
}

func (l *websocketLimitLog) Debugf(format string, args ...any) {
	l.debug.Add(fmt.Sprintf(format, args...))
}

func (l *websocketLimitLog) Warnf(format string, args ...any) {
	l.Errorf(format, args...)
}

type websocketFailoverProbe struct {
	limit     websocketFailoverLimit
	phase     *atomic.Bool
	clock     *clocktest.Fake
	started   time.Time
	registry  *metrics.Registry
	log       websocketLimitLog
	entered   testwait.Stream[websocketHeldIntrospection]
	closed    testwait.Stream[error]
	proof     testwait.Stream[*websocketRouteAttempt]
	held      chan struct{}
	release   func()
	proofHeld atomic.Bool
}

func newWebsocketFailoverProbe(t *testing.T, limit websocketFailoverLimit, phase *atomic.Bool, fake *clocktest.Fake) *websocketFailoverProbe {
	t.Helper()
	held := make(chan struct{})
	return &websocketFailoverProbe{limit: limit, phase: phase, clock: fake, started: fake.Now(), registry: metrics.New(), held: held, release: sync.OnceFunc(func() { close(held) })}
}

func (p *websocketFailoverProbe) deciding(decide natscallout.DecideFunc) natscallout.DecideFunc {
	if p.limit != websocketDecisionLimit && p.limit != websocketCalloutReplyLimit {
		return decide
	}
	return func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		if !p.phase.Load() {
			return decide(ctx, deps, services, req)
		}
		introspect := deps.Introspect
		deps.Introspect = func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			p.entered.Add(websocketHeldIntrospection{request: req, ctx: ctx})
			if p.limit == websocketDecisionLimit {
				select {
				case <-ctx.Done():
					return oauthwire.Introspection{}, ctx.Err()
				case <-p.held:
				}
			} else {
				<-p.held
			}
			return introspect(ctx, token)
		}
		return decide(ctx, deps, services, req)
	}
}

func (p *websocketFailoverProbe) beforeProof(route *websocketFailoverRoute) {
	if p.limit != websocketConnectLimit || !p.phase.Load() || !p.proofHeld.CompareAndSwap(false, true) {
		return
	}
	select {
	case <-route.firstReady:
	case <-p.held:
		return
	}
	attempt := route.first.Load()
	p.proof.Add(attempt)
	select {
	case <-attempt.hubClosed:
	case <-p.held:
	}
}

func (p *websocketFailoverProbe) count(outcome, reason string) int {
	prefix := `broker_nats_callout_decisions_total{`
	labels := `outcome="` + outcome + `",reason="` + reason + `"}`
	total := 0
	for _, line := range strings.Split(string(p.registry.Text("broker_nats_callout_decisions_total")), "\n") {
		if strings.HasPrefix(line, prefix) && strings.Contains(line, labels) {
			value, err := strconv.Atoi(line[strings.LastIndexByte(line, ' ')+1:])
			if err == nil {
				total += value
			}
		}
	}
	return total
}

func (p *websocketFailoverProbe) requireLimit(t *testing.T, hub *natsserver.Server, route *websocketFailoverRoute, service *natscallout.Service, conn *natsgo.Conn, reconnected <-chan struct{}, failures *websocketRetryErrors, dials *testwait.Stream[websocketDialAttempt], token string) {
	t.Helper()
	if p.limit == websocketHandshakeLimit || p.limit == websocketConnectLimit {
		testwait.Receive(t, "the first configured-name connection to the failover hub", route.firstReady)
		attempt := route.first.Load()
		if p.limit == websocketConnectLimit {
			require.Same(t, attempt, testwait.Next(t, "the held proof on the first failover connection", &p.proof, func(*websocketRouteAttempt) bool { return true }))
		}
		testwait.Receive(t, "the failover hub to close the stalled socket before route cleanup", attempt.hubClosed)
		if p.limit == websocketHandshakeLimit {
			from := "websocket: TLS handshake error from " + attempt.peer + ": "
			testwait.Next(t, "the failover hub's matching TLS handshake timeout", &p.log.Stream, func(line string) bool {
				return strings.HasPrefix(line, from) && strings.HasSuffix(line, "i/o timeout")
			})
		} else {
			_, portText, err := net.SplitHostPort(attempt.peer)
			require.NoError(t, err)
			port, err := strconv.Atoi(portText)
			require.NoError(t, err)
			testwait.Until(t, "the failover socket's recorded CONNECT authentication timeout", func() (any, bool) {
				closed, err := hub.Connz(&natsserver.ConnzOptions{State: natsserver.ConnClosed})
				if err != nil {
					return err, false
				}
				for _, entry := range closed.Conns {
					if entry.Port == port && entry.Type == "websocket" && entry.Reason == "Authentication Timeout" {
						return entry, true
					}
				}
				return closed.Conns, false
			})
		}
	} else {
		for range 2 {
			request := testwait.Next(t, "an introspection held on the failover hub", &p.entered, func(websocketHeldIntrospection) bool { return true })
			require.Equal(t, hub.ID(), request.request.ServerID)
			require.Equal(t, token, request.request.Token)
			require.NotEmpty(t, request.request.Nonce)
			require.NotEmpty(t, request.request.UserNkey)
			require.NoError(t, request.ctx.Err(), "the intended product limit must not lose to an earlier refusal")
			if p.limit == websocketDecisionLimit {
				p.clock.Advance(1500 * time.Millisecond)
				testwait.Receive(t, "the deployed decision budget to end the held introspection", request.ctx.Done())
				require.ErrorIs(t, request.ctx.Err(), context.DeadlineExceeded)
			} else {
				testwait.Next(t, "the hub's callout-reply timeout while introspection is held", &p.log.debug, func(line string) bool {
					return strings.HasPrefix(line, "Authorization callout response not received in time on account ")
				})
			}
		}
		require.ErrorIs(t, testwait.Next(t, "the strict client to close after two authorization refusals", &p.closed, func(error) bool { return true }), natsgo.ErrAuthorization)
		failures.Lock()
		attemptErrors, asyncErrors := failures.attempts, failures.asynchronous
		failures.Unlock()
		require.Len(t, attemptErrors, 2)
		require.Len(t, asyncErrors, 2)
		for _, err := range append(append([]error(nil), attemptErrors...), asyncErrors...) {
			require.ErrorIs(t, err, natsgo.ErrAuthorization)
		}
		require.Equal(t, attemptErrors[0].Error(), attemptErrors[1].Error())
		if p.limit == websocketDecisionLimit {
			testwait.Until(t, "both decisions refused for the deployed budget", func() (int, bool) {
				count := p.count("refused", "budget")
				return count, count == 2
			})
			require.Equal(t, 3*time.Second, p.clock.Now().Sub(p.started), "each 1.5s decision must expire before its 8s answer validity")
		} else {
			require.Equal(t, p.started, p.clock.Now())
			admitted := p.count("admitted", "")
			require.Equal(t, 1, admitted, "only the initial client may have an admission before late replies")
			p.release()
			testwait.Until(t, "the two late normal answers to be sent after client close", func() (int, bool) {
				count := p.count("admitted", "")
				return count, count == admitted+2
			})
			require.NoError(t, service.Ready(testwait.Context(t)))
			open, err := hub.Connz(nil)
			require.NoError(t, err)
			for _, entry := range open.Conns {
				require.NotEqual(t, "websocket", entry.Type, "a late answer admitted a WebSocket client")
			}
			require.True(t, conn.IsClosed(), "late replies must admit nobody")
		}
		select {
		case <-reconnected:
			t.Fatal("the strict client reconnected after the product refused its stalled attempts")
		default:
		}
	}
	require.Equal(t, "nats.internal.example:443", testwait.Next(t, "the configured failover dial destination", dials, func(attempt websocketDialAttempt) bool { return attempt.reconnect }).address)
}

type websocketRouteAttempt struct {
	peer      string
	hubClosed chan struct{}
}

type websocketFailoverRoute struct {
	address    string
	target     atomic.Value
	first      atomic.Pointer[websocketRouteAttempt]
	firstReady chan struct{}
}

func startWebsocketFailoverRoute(t *testing.T, initial string, probe *websocketFailoverProbe, forcing *reconnectForcing) *websocketFailoverRoute {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(testport.LoopbackIP().String(), "0"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	route := &websocketFailoverRoute{address: listener.Addr().String(), firstReady: make(chan struct{})}
	route.target.Store(initial)
	forcing.bindRoute(&route.target, initial)
	var workers sync.WaitGroup
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			if forcing.accept(in) {
				continue
			}
			out, err := (&net.Dialer{}).DialContext(ctx, "tcp", route.target.Load().(string))
			if err != nil {
				_ = in.Close()
				continue
			}
			attempt := &websocketRouteAttempt{peer: out.LocalAddr().String(), hubClosed: make(chan struct{})}
			first := probe.phase.Load() && route.first.CompareAndSwap(nil, attempt)
			if first {
				close(route.firstReady)
			}
			stopClose := context.AfterFunc(ctx, func() { _ = in.Close(); _ = out.Close() })
			workers.Add(2)
			go func() {
				defer workers.Done()
				defer stopClose()
				defer in.Close()
				defer out.Close()
				if first && probe.limit == websocketHandshakeLimit {
					select {
					case <-attempt.hubClosed:
					case <-ctx.Done():
						return
					}
				}
				_, _ = io.Copy(out, in)
			}()
			go func() {
				defer workers.Done()
				defer stopClose()
				defer in.Close()
				defer out.Close()
				buffer := make([]byte, 32*1024)
				for {
					n, readErr := out.Read(buffer)
					if n > 0 {
						if _, err := in.Write(buffer[:n]); err != nil {
							return
						}
					}
					if readErr != nil {
						if ctx.Err() == nil && !errors.Is(readErr, net.ErrClosed) {
							close(attempt.hubClosed)
						}
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() { cancel(); _ = listener.Close(); workers.Wait() })
	return route
}
