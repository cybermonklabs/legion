//go:build unix

package natscallout

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionOption is a session's credential as natscred.Session presents it, on a token source of
// the test's own: each CONNECT takes the token current answers once, signs the nonce the server
// sent that connection for it, and sends that same token.
func sessionOption(key *ecdsa.PrivateKey, current func() string) nats.Option {
	var mu sync.Mutex
	presented := ""
	sign := func(nonce []byte) ([]byte, error) {
		token := current()
		proof, err := cipherclient.ConnectionProof(key, token, string(nonce))
		mu.Lock()
		presented = token
		mu.Unlock()
		return []byte(proof), err
	}
	return func(o *nats.Options) error {
		if err := nats.UserJWT(func() (string, error) { return "-", nil }, sign)(o); err != nil {
			return err
		}
		return nats.TokenHandler(func() string { mu.Lock(); defer mu.Unlock(); return presented })(o)
	}
}

type reconnectGate struct {
	net.Dialer
	initial atomic.Bool
	ready   <-chan struct{}
}

func (d *reconnectGate) Dial(network, address string) (net.Conn, error) {
	if d.initial.Swap(true) {
		<-d.ready
	}
	return d.Dialer.Dial(network, address)
}

func TestQueuedConnectionsAreReadmittedAfterAHubRestart(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	sessions := sessionsNamed(t, "ses_restart", 3)
	introspect := introspector(sessions...)
	first := startService(t, url, keys, Deps{Introspect: introspect}, Decide)

	dial := make([]func(), len(sessions))
	conns := make([]*nats.Conn, len(sessions))
	rejoined := make(chan *nats.Conn, 2*len(sessions))
	for index, s := range sessions {
		gate := make(chan struct{})
		dial[index] = sync.OnceFunc(func() { close(gate) })
		conn, err := nats.Connect(url, sessionOption(s.key, func() string { return s.token }), nats.MaxReconnects(1),
			nats.SetCustomDialer(&reconnectGate{Dialer: net.Dialer{Timeout: 2 * time.Second}, ready: gate}),
			nats.ReconnectHandler(func(nc *nats.Conn) { rejoined <- nc }),
			nats.ClosedHandler(func(nc *nats.Conn) { rejoined <- nc }))
		require.NoError(t, err)
		conns[index] = conn
		t.Cleanup(conn.Close)
		t.Cleanup(dial[index])
	}

	first.Close()
	server.Restart(t, testnats.CalloutConfig(keys))
	now := time.Now()
	fake := clocktest.New(now)
	registry := metrics.New()
	decide, entered, release := holdingDecision(sessions[0])
	back := startTuned(t, url, keys, Deps{Clock: fake, Introspect: introspect, Metrics: NewMetrics(registry)}, decide,
		replicaSlots(1), replicaWaitingBound(len(sessions)-1))
	t.Cleanup(release)

	dial[0]()
	testwait.Receive(t, "first reconnect to take the decision slot", entered)
	for _, reconnect := range dial[1:] {
		reconnect()
	}
	fake.AwaitArmedCountAt(t, "decision budgets for all reconnects", now.Add(decideBudget), len(sessions))
	select {
	case <-rejoined:
		t.Fatal("a connection returned while the decision slot was held")
	default:
	}
	fake.Advance(minimumDecision)
	release()
	var admitted []*nats.Conn
	for range sessions {
		nc := testwait.Receive(t, "client to reconnect", rejoined)
		require.True(t, nc.IsConnected(), "client was not readmitted: %v", nc.LastError())
		admitted = append(admitted, nc)
		require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
	}
	require.ElementsMatch(t, conns, admitted)
	back.Close()
	require.Equal(t, len(sessions), countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_decisions_total{") && strings.Contains(line, `outcome="admitted"`)
	}))
	require.Zero(t, droppedFor(t, registry, dropPastBounds))
}

// A connection already open stays open while the auth service is stopped, and receives on its
// own channel, until the user it was admitted as expires; the server then closes it. Once the
// service answers again it reconnects with the live token its client holds by then, and receives
// again.
//
// The server arms a user's expiry once, at admission, so a round trip on ses_a's connection, whose
// user expires with its two-second token, would have to finish inside those two seconds. So ses_b's
// connection, whose user lives the product's ten minutes, receives while the service is stopped and
// stays open through ses_a's expiry, and ses_a's connection is only admitted and then seen closed:
// no earlier than its user's expiry, and by the server for that expiry, as its record of the
// connections it closed says. ses_a's token expires at the first whole second at least two seconds
// after its introspection, and the broker answers it live only until then, so no setup step spends
// that life and its reconnect is refused once it has expired. Beside the expiry, the product bound
// under test is the hub's authorization window (testnats.CalloutAuthTimeout, 2 s), inside which
// each connect here is admitted; every wait of the test's own runs to its give-up.
func TestConnectionsSurviveTheAuthServiceStoppingUntilTheirUserExpires(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	static, staticSeed := publisher(t)
	server, url := testnats.StartWithCalloutServer(t, keys, static)
	a := newSession(t, "ses_a", 15*time.Minute)
	renewed := *a
	renewed.token = "renewed-access-token-of-ses_a"
	b := newSession(t, "ses_b", 15*time.Minute)
	read := introspector(b, &renewed)
	var expiry atomic.Int64
	deps := Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		if token != a.token {
			return read(ctx, token)
		}
		// The answer names its expiry in whole seconds, so it is rounded up to keep two seconds.
		expiry.CompareAndSwap(0, unixAtOrAfter(time.Now().Add(2*time.Second)))
		answer := a.answer
		answer.ExpiresAt = expiry.Load()
		answer.Active = time.Now().Before(time.Unix(answer.ExpiresAt, 0))
		return answer, nil
	}}
	service := startService(t, url, keys, deps, Decide)
	pub, err := testnats.ConnectSeed(t, url, staticSeed)
	require.NoError(t, err)
	defer pub.Close()

	var farDisconnected atomic.Int64
	far, err := nats.Connect(url, sessionOption(b.key, func() string { return b.token }), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect(),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { farDisconnected.Add(1) }))
	require.NoError(t, err)
	defer far.Close()
	farOwn, err := far.SubscribeSync(bus.DeliverSubject(b.id))
	require.NoError(t, err)
	require.NoError(t, far.FlushWithContext(testnats.Context(t)))

	var current atomic.Value
	current.Store(a.token)
	option := sessionOption(a.key, func() string { return current.Load().(string) })
	var disconnectedAt, reconnected atomic.Int64
	nc, err := nats.Connect(url, option, nats.IgnoreAuthErrorAbort(), nats.Timeout(testwait.UntilGiveUp(t)), nats.MaxReconnects(-1),
		nats.ReconnectWait(200*time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnectedAt.CompareAndSwap(0, time.Now().UnixNano()) }),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected.Add(1) }))
	require.NoError(t, err)
	defer nc.Close()
	first, err := nc.GetClientID()
	require.NoError(t, err)
	// No flush: its round trip would have to beat the user's expiry. nats.go writes the
	// subscription again at the reconnect, and the receive after it flushes first.
	own, err := nc.SubscribeSync(bus.DeliverSubject(a.id))
	require.NoError(t, err)

	service.Close()
	receive(t, pub, far, farOwn, b.id, "while the service is stopped")

	testwait.Eventually(t, "the server closing the connection when its user expires", func() bool {
		return disconnectedAt.Load() != 0
	})
	require.False(t, nc.IsConnected(), "the connection outlived its user")
	if closed, expires := time.Unix(0, disconnectedAt.Load()), time.Unix(expiry.Load(), 0); closed.Before(expires) {
		t.Fatalf("ses_a's connection closed at %s, before its user's expiry at %s", closed.Format(time.RFC3339Nano), expires.Format(time.RFC3339))
	}
	require.True(t, far.IsConnected(), "ses_b's connection, whose user lives ten minutes, closed while the service was stopped")
	require.Zero(t, farDisconnected.Load(), "ses_b's connection, whose user lives ten minutes, was dropped while the service was stopped")

	current.Store(renewed.token)
	startService(t, url, keys, deps, Decide)
	testwait.Eventually(t, "the reconnect once the service answers again", func() bool {
		return reconnected.Load() > 0 && nc.IsConnected()
	})
	receive(t, pub, nc, own, a.id, "after the service is back")
	var expired []uint64
	for _, conn := range server.Connections(t) {
		if conn.Reason == "Authentication Expired" {
			expired = append(expired, conn.Cid)
		}
	}
	require.Equal(t, []uint64{first}, expired, "the connections the server closed because their user expired; want ses_a's first connection alone")
}

func receive(t *testing.T, pub, conn *nats.Conn, own *nats.Subscription, id, payload string) {
	t.Helper()
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	require.NoError(t, pub.Publish(bus.DeliverSubject(id), []byte(payload)))
	require.NoError(t, pub.FlushWithContext(testnats.Context(t)))
	msg, err := own.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "%s received nothing on its own channel", id)
	require.Equal(t, payload, string(msg.Data))
}

func unixAtOrAfter(at time.Time) int64 {
	seconds := at.Unix()
	if at.After(time.Unix(seconds, 0)) {
		seconds++
	}
	return seconds
}

// hubGaveUp is what nats-server logs, at debug level only, for an authorization request no service
// answered inside its authorization timeout (server/auth_callout.go:462-463). The server then
// refuses that client itself, and an answer arriving after it is read by no one.
const hubGaveUp = "not received in time"

// hubReadLine is how nats-server writes the refusal it read from the auth service, at every log
// level, with no client id (server/auth_callout.go, v2.15.1): the hub read the service's answer
// inside its authorization timeout, so its timer for that request ended.
const hubReadLine = "[WRN] Auth callout service returned an error: "

// hubReadRefusals is how many refusals whose reason begins with reason server's log says it read
// from the auth service. The line can reach the log after the client has heard its refusal, so a
// test waits for the count to rise (testwait.Until) rather than reading it once.
func hubReadRefusals(server *testnats.Server, reason string) int {
	return hubReadRefusalsIn(server.Log(), reason)
}

func hubReadRefusalsIn(log, reason string) int {
	return linesWithPrefix(log, hubReadLine+reason)
}

// hubGaveUps is how many requests server's log says it gave up on (hubGaveUp), which a debug hub
// alone writes.
func hubGaveUps(server *testnats.Server) int { return hubGaveUpsIn(server.Log()) }

func hubGaveUpsIn(log string) int {
	const prefix = "[DBG] Authorization callout response " + hubGaveUp + " on account "
	return linesWithPrefix(log, prefix)
}

func linesWithPrefix(log, prefix string) int {
	count := 0
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

// debugCalloutConfig is testnats.CalloutConfig with nats-server's debug log on, so that hubGaveUp
// reaches Server.Log: without it a test that reads the server's log for one reads nothing,
// whatever the service does.
func debugCalloutConfig(keys testnats.CalloutKeys) string {
	return withDebug(testnats.CalloutConfig(keys))
}

func withDebug(config string) string {
	return config + "\ndebug: true\n"
}

// startDebugCalloutServer is testnats.StartWithCalloutServer with the server's debug log on: the
// fixture names no debug, so the server is restarted with the same configuration and debug added.
func startDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, debugCalloutConfig(keys))
	return server, url
}

// startQuickCalloutServer is testnats.StartWithCalloutServer with the server's authorization
// timeout at controlHubTimeout: the fixture names the deployed hub's, so the server is restarted at
// once with quickCalloutConfig (restartQuickCalloutServer).
func startQuickCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	restartQuickCalloutServer(t, server, keys)
	return server, url
}

// startQuickDebugCalloutServer also enables debug so the hub logs when it gives up on a request.
func startQuickDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, withDebug(quickCalloutConfig(t, keys)))
	requireQuickCalloutTimeout(t, server)
	return server, url
}

// restartQuickCalloutServer restarts server with quickCalloutConfig, and fails the test unless its
// /varz then reports controlHubTimeout as its authorization timeout (hubAuthTimeout).
func restartQuickCalloutServer(t *testing.T, server *testnats.Server, keys testnats.CalloutKeys) {
	t.Helper()
	server.Restart(t, quickCalloutConfig(t, keys))
	requireQuickCalloutTimeout(t, server)
}

func requireQuickCalloutTimeout(t *testing.T, server *testnats.Server) {
	t.Helper()
	require.Equal(t, controlHubTimeout.Seconds(), hubAuthTimeout(t, server), "the hub's /varz auth_timeout")
}

// controlHubTimeout is the authorization timeout of a test hub whose requests go unanswered by
// design (quickCalloutConfig), a quarter of the deployed hub's two seconds. These tests need the
// hub to refuse the client when the timeout passes, not to wait the deployed two seconds.
const controlHubTimeout = 500 * time.Millisecond

// quickCalloutConfig is testnats.CalloutConfig with the server's authorization timeout at
// controlHubTimeout, "timeout: 0.5" (calloutConfigWithTimeout).
func quickCalloutConfig(t *testing.T, keys testnats.CalloutKeys) string {
	t.Helper()
	return calloutConfigWithTimeout(t, keys, controlHubTimeout)
}

// calloutConfigWithTimeout is testnats.CalloutConfig with the server's authorization timeout at
// timeout: its one line "timeout: 2" (testnats.CalloutAuthTimeout) put as that many seconds. It
// fails the test if that line does not appear exactly once, since then the hub would not use
// timeout.
func calloutConfigWithTimeout(t *testing.T, keys testnats.CalloutKeys, timeout time.Duration) string {
	t.Helper()
	config := testnats.CalloutConfig(keys)
	line := fmt.Sprintf("\n  timeout: %d\n", testnats.CalloutAuthTimeout)
	if count := strings.Count(config, line); count != 1 {
		t.Fatalf("testnats.CalloutConfig holds the line %q %d times, want once:\n%s", strings.TrimSpace(line), count, config)
	}
	return strings.Replace(config, line, "\n  timeout: "+strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)+"\n", 1)
}

// hubVarz is what the tests here read of the hub's /varz: total_connections (hubConnects) and
// auth_timeout (hubAuthTimeout), each nil where /varz does not name it.
type hubVarz struct {
	TotalConnections *int64   `json:"total_connections"`
	AuthTimeout      *float64 `json:"auth_timeout"`
}

// readHubVarz reads server's /varz, which must answer 200 with a JSON body.
func readHubVarz(t *testing.T, server *testnats.Server) hubVarz {
	t.Helper()
	resp, err := http.Get(server.MonitorURL() + "/varz")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the hub's /varz")
	var varz hubVarz
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&varz))
	return varz
}

// hubAuthTimeout is how long server waits for the auth service's answer before it refuses the
// client, as its /varz reports it: auth_timeout, a JSON number of seconds (2 at
// testnats.CalloutConfig, 0.5 at quickCalloutConfig).
func hubAuthTimeout(t *testing.T, server *testnats.Server) float64 {
	t.Helper()
	varz := readHubVarz(t, server)
	require.NotNil(t, varz.AuthTimeout, "the hub's /varz names no auth_timeout")
	return *varz.AuthTimeout
}

// refusedFor is how many connections registry counts refused under label, of every kind.
func refusedFor(t *testing.T, registry *metrics.Registry, label string) int {
	t.Helper()
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_decisions_total{") && strings.Contains(line, `outcome="refused",reason="`+label+`"}`)
	})
}

// droppedFor is how many requests registry counts dropped under the given drop reason.
func droppedFor(t *testing.T, registry *metrics.Registry, reason int) int {
	t.Helper()
	prefix := `broker_nats_callout_dropped_total{reason="` + dropLabels[reason] + `"} `
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, prefix)
	})
}

// decisionCounts is every line of registry's decision and drop counters, joined on one line, for a
// failure that says why a client was refused. A client refused under load was refused because the
// decision or the hub ran out of a budget, and these counts say which: a hold read past the
// decision's budget is refused hold_unknown, a decision past its own budget is refused budget, a
// request the replica dropped unanswered, which the hub refuses at its own timeout, is counted
// dropped, and an answer the hub got past that timeout is counted admitted although its client
// was refused. The replica counts each request after it acts on it, so the counts are read at
// once and can miss the request the failure is about.
func decisionCounts(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(scrape(t, registry), "\n") {
		if strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || strings.HasPrefix(line, "broker_nats_callout_dropped_total{") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "; ")
}

// countedFor is the sum of registry's counter lines that counts says to count.
func countedFor(t *testing.T, registry *metrics.Registry, counts func(line string) bool) int {
	t.Helper()
	total := 0
	for _, line := range strings.Split(scrape(t, registry), "\n") {
		if !counts(line) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		require.NoError(t, err, "a counter line: %s", line)
		total += n
	}
	return total
}

func TestAnOverflowRefusalDoesNotBlockTheNextDelivery(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	sessions := sessionsNamed(t, "ses_overflow", 4)
	now := time.Now()
	fake := clocktest.New(now)
	registry := metrics.New()
	decide, deciding, releaseDecision := holdingDecision(sessions[0])
	refusing, refusalGate := make(chan struct{}), make(chan struct{})
	releaseRefusal := sync.OnceFunc(func() { close(refusalGate) })
	service := startTuned(t, url, keys, Deps{Clock: fake, Introspect: introspector(sessions...), Metrics: NewMetrics(registry)}, decide,
		replicaSlots(1), replicaWaitingBound(1), replicaRefusingBound(1), replicaRefusalWork(func() {
			close(refusing)
			<-refusalGate
		}))
	t.Cleanup(releaseDecision)
	t.Cleanup(releaseRefusal)

	first := connectSessionInBackground(t, url, sessions[0])
	testwait.Receive(t, "first decision to take the slot", deciding)
	second := connectSessionInBackground(t, url, sessions[1])
	fake.AwaitArmedCountAt(t, "the waiting client's budget", now.Add(decideBudget), 2)
	third := connectSessionInBackground(t, url, sessions[2])
	testwait.Receive(t, "the overflow refusal to be held", refusing)
	fourth := connectSessionInBackground(t, url, sessions[3])
	testwait.Until(t, "the next delivery to be dropped past both bounds", func() (int, bool) {
		count := droppedFor(t, registry, dropPastBounds)
		return count, count == 1
	})
	releaseRefusal()
	releaseDecision()

	require.NoError(t, testwait.Receive(t, "the first decision", first))
	require.NoError(t, testwait.Receive(t, "the queued decision", second))
	require.ErrorIs(t, testwait.Receive(t, "the overflow refusal", third), nats.ErrAuthorization)
	require.ErrorIs(t, testwait.Receive(t, "the dropped client's refusal by the hub", fourth), nats.ErrAuthorization)
	service.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelWaitingBound))
	require.Equal(t, 1, droppedFor(t, registry, dropPastBounds))
}

func TestARefusalForNoCredentialDoesNotBlockTheNextDelivery(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	live := newSession(t, "ses_after_refusal", 15*time.Minute)
	registry := metrics.New()
	refusing, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	service := startTuned(t, url, keys, Deps{Clock: clocktest.New(time.Now()), Introspect: introspector(live), Metrics: NewMetrics(registry)}, Decide,
		replicaSlots(2), replicaRefusalWork(func() {
			close(refusing)
			<-gate
		}))
	t.Cleanup(release)
	result := make(chan error, 1)
	go func() {
		nc, err := nats.Connect(url, nats.NoReconnect())
		if nc != nil {
			nc.Close()
		}
		result <- err
	}()
	testwait.Receive(t, "the refusal to be held", refusing)
	_, err := connectSession(t, url, live, nil)
	require.NoError(t, err, "the next client could not connect while a refusal was held")
	release()
	require.ErrorIs(t, testwait.Receive(t, "the refused client", result), nats.ErrAuthorization)
	service.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelNoCredential))
}
