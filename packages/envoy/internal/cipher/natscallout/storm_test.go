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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	initial atomic.Bool
	ready   <-chan struct{}
}

func (d *reconnectGate) Dial(network, address string) (net.Conn, error) {
	if d.initial.Swap(true) {
		<-d.ready
	}
	return net.Dial(network, address)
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
			nats.Timeout(testwait.UntilGiveUp(t)), nats.SetCustomDialer(&reconnectGate{ready: gate}),
			nats.ReconnectHandler(func(nc *nats.Conn) { rejoined <- nc }),
			nats.ClosedHandler(func(nc *nats.Conn) { rejoined <- nc }))
		require.NoError(t, err)
		conns[index] = conn
		t.Cleanup(conn.Close)
		t.Cleanup(dial[index])
	}

	first.Close()
	restartPatientCalloutServer(t, server, keys)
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
	var life, expiry, issued, decided atomic.Int64
	deps := Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		if token != a.token {
			return read(ctx, token)
		}
		expiry.CompareAndSwap(0, unixAtOrAfter(time.Now().Add(time.Duration(life.Load()))))
		answer := a.answer
		answer.ExpiresAt = expiry.Load()
		answer.Active = time.Now().Before(time.Unix(answer.ExpiresAt, 0))
		return answer, nil
	}, Now: func() time.Time {
		now := time.Now()
		decided.Store(now.Unix())
		return now
	}}
	service := startService(t, url, keys, deps, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		issued.Store(req.IssuedAt.Unix())
		return Decide(ctx, deps, services, req)
	})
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
	var nc *nats.Conn
	var first uint64
	var ends time.Time
	for lives := 2 * time.Second; ; lives *= 2 {
		life.Store(int64(lives))
		expiry.Store(0)
		nc, err = nats.Connect(url, option, nats.IgnoreAuthErrorAbort(), nats.Timeout(testwait.UntilGiveUp(t)), nats.MaxReconnects(-1),
			nats.ReconnectWait(200*time.Millisecond))
		if err == nil {
			defer nc.Close()
			first, err = nc.GetClientID()
		}
		at := expiry.Load()
		left := at - decided.Load()
		ends = time.Unix(issued.Load()+left, 0)
		if at == 0 || time.Now().Before(ends) {
			break
		}
		if nc != nil {
			nc.Close()
		}
	}
	require.NoError(t, err)
	own, err := nc.SubscribeSync(bus.DeliverSubject(a.id))
	require.NoError(t, err)

	service.Close()
	receive(t, pub, far, farOwn, b.id, "while the service is stopped")

	testwait.Until(t, "the server closing the connection when its user expires", func() (nats.Status, bool) {
		status := nc.Status()
		return status, status != nats.CONNECTED
	})
	require.True(t, far.IsConnected(), "ses_b's connection, whose user lives ten minutes, closed while the service was stopped")
	require.Zero(t, farDisconnected.Load(), "ses_b's connection, whose user lives ten minutes, was dropped while the service was stopped")

	current.Store(renewed.token)
	startService(t, url, keys, deps, Decide)
	testwait.Until(t, "the reconnect once the service answers again", func() (nats.Status, bool) {
		status := nc.Status()
		return status, status == nats.CONNECTED
	})
	receive(t, pub, nc, own, a.id, "after the service is back")
	var expired []uint64
	for _, conn := range server.Connections(t) {
		if conn.Reason == "Authentication Expired" && conn.Cid >= first {
			expired = append(expired, conn.Cid)
			require.False(t, conn.Stop.Before(ends), "the server closed ses_a's connection at %s, before its login's end at %s", conn.Stop, ends)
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

const hubGaveUp = "not received in time"

const hubReadLine = "[WRN] Auth callout service returned an error: "

func hubReadRefusals(server *testnats.Server, reason string) int {
	return hubReadRefusalsIn(server.Log(), reason)
}

func hubReadRefusalsIn(log, reason string) int {
	return linesWithPrefix(log, hubReadLine+reason)
}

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

func debugCalloutConfig(keys testnats.CalloutKeys) string {
	return withDebug(testnats.CalloutConfig(keys))
}

func withDebug(config string) string {
	return config + "\ndebug: true\n"
}

func startDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, debugCalloutConfig(keys))
	return server, url
}

func startQuickCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	restartQuickCalloutServer(t, server, keys)
	return server, url
}

func startQuickDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, withDebug(quickCalloutConfig(t, keys)))
	requireQuickCalloutTimeout(t, server)
	return server, url
}

func restartQuickCalloutServer(t *testing.T, server *testnats.Server, keys testnats.CalloutKeys) {
	t.Helper()
	server.Restart(t, quickCalloutConfig(t, keys))
	requireQuickCalloutTimeout(t, server)
}

func requireQuickCalloutTimeout(t *testing.T, server *testnats.Server) {
	t.Helper()
	require.Equal(t, controlHubTimeout.Seconds(), hubAuthTimeout(t, server), "the hub's /varz auth_timeout")
}

const controlHubTimeout = 500 * time.Millisecond

func quickCalloutConfig(t *testing.T, keys testnats.CalloutKeys) string {
	t.Helper()
	return calloutConfigWithTimeout(t, keys, controlHubTimeout)
}

func calloutConfigWithTimeout(t *testing.T, keys testnats.CalloutKeys, timeout time.Duration, static ...testnats.StaticUser) string {
	t.Helper()
	return withHubTimeout(t, testnats.CalloutConfig(keys, static...), timeout)
}

func withHubTimeout(t *testing.T, config string, timeout time.Duration) string {
	t.Helper()
	line := fmt.Sprintf("\n  timeout: %d\n", testnats.CalloutAuthTimeout)
	if count := strings.Count(config, line); count != 1 {
		t.Fatalf("the hub's config holds the line %q %d times, want once:\n%s", strings.TrimSpace(line), count, config)
	}
	return strings.Replace(config, line, "\n  timeout: "+strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)+"\n", 1)
}

type hubVarz struct {
	TotalConnections *int64   `json:"total_connections"`
	AuthTimeout      *float64 `json:"auth_timeout"`
}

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

func hubAuthTimeout(t *testing.T, server *testnats.Server) float64 {
	t.Helper()
	varz := readHubVarz(t, server)
	require.NotNil(t, varz.AuthTimeout, "the hub's /varz names no auth_timeout")
	return *varz.AuthTimeout
}

func refusedFor(t *testing.T, registry *metrics.Registry, label string) int {
	t.Helper()
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_decisions_total{") && strings.Contains(line, `outcome="refused",reason="`+label+`"}`)
	})
}

func droppedFor(t *testing.T, registry *metrics.Registry, reason int) int {
	t.Helper()
	prefix := `broker_nats_callout_dropped_total{reason="` + dropLabels[reason] + `"} `
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, prefix)
	})
}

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
	_, url := startPatientDebugCalloutServer(t, keys)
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
	giveUp := testwait.UntilGiveUp(t)
	go func() {
		nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(giveUp))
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
