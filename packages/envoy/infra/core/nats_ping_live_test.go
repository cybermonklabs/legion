//go:build natslive

package core_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Use the pinned broker's client and monitoring endpoints. Wait for protocol messages and
// subscription changes, not for a particular amount of wall-clock time to pass.

const (
	// calloutQueue is the queue group both replicas answer authorization requests in.
	calloutQueue = "example-auth-service"
	// calloutSubject is the subject nats-server sends its authorization requests on, which every
	// replica of the auth service subscribes to (calloutRig.connectService).
	calloutSubject = "$SYS.REQ.USER.AUTH"
	// replicaA is the name of the replica that hangs, as the server's /connz lists it.
	replicaA            = "example-replica-a"
	clientsAfterTheHang = 20
	// stalledClient is the name of the stalled client, as the server's /connz lists it.
	stalledClient = "example-stalled-client"
	// staleConnection is the reason nats-server's /connz gives a connection its ping timer closed
	// (server/client.go:5987-5991 closes it as StaleConnection, which monitor.go:2659-2660 names).
	staleConnection = "Stale Connection"
)

func startPingReplica(t *testing.T, rig *calloutRig, server *testnats.ReleaseServer) (*testnats.Proxy, uint64) {
	t.Helper()
	proxy := testnats.StartProxy(t, server.URL)
	rig.connectService(t, proxy.URL(), calloutQueue, natsgo.Name(replicaA))
	ctx := testwait.Context(t)
	opened, listed := connection(t, ctx, server.MonitorURL, "open", replicaA)
	require.True(t, listed, "the broker does not list replica A before the hang")
	requireSubscriptionListed(t, ctx, server.MonitorURL, replicaA, opened.Cid)
	return proxy, opened.Cid
}

// stalledClientWire speaks only enough NATS to connect as a keyed user and exchange pings.
// Unlike the normal Go client it only answers the pings the test explicitly selects.
func stalledClientWire(t *testing.T, uri, seed string) *bufio.Reader {
	t.Helper()
	address, err := url.Parse(uri)
	require.NoError(t, err)
	ctx := testwait.Context(t)
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address.Host)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		require.NoError(t, conn.SetDeadline(deadline))
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	info, found := strings.CutPrefix(line, "INFO ")
	require.True(t, found, "first reply was %q", line)
	var hello struct {
		Nonce string `json:"nonce"`
	}
	require.NoError(t, json.Unmarshal([]byte(info), &hello))
	require.NotEmpty(t, hello.Nonce)
	key, err := nkeys.FromSeed([]byte(seed))
	require.NoError(t, err)
	defer key.Wipe()
	public, err := key.PublicKey()
	require.NoError(t, err)
	signature, err := key.Sign([]byte(hello.Nonce))
	require.NoError(t, err)
	connect, err := json.Marshal(map[string]any{
		"name": stalledClient, "nkey": public, "sig": base64.RawURLEncoding.EncodeToString(signature),
		"verbose": false, "pedantic": false,
	})
	require.NoError(t, err)
	_, err = fmt.Fprintf(conn, "CONNECT %s\r\nPING\r\n", connect)
	require.NoError(t, err)
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		if line == "PONG\r\n" {
			break
		}
		require.Equal(t, "PING\r\n", line, "complete the initial handshake")
		_, err = io.WriteString(conn, "PONG\r\n")
		require.NoError(t, err)
	}
	return reader
}

func readNATSMonitor(t *testing.T, ctx context.Context, monitor, path string, out any) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode, "%s", path)
	require.NoError(t, json.NewDecoder(response.Body).Decode(out), "%s", path)
}

// connz is what the broker's /connz says of one connection.
type connz struct {
	Cid    uint64 `json:"cid"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// connection finds the connection named name among the server's /connz in state, open or closed,
// and whether the server lists it. ctx bounds the read, the caller's testwait.Context: the test's
// deadline, which also names a /connz that never answers. A server on a loaded runner answers late,
// and how late is not what these tests measure.
func connection(t *testing.T, ctx context.Context, monitor, state, name string) (connz, bool) {
	t.Helper()
	var page struct {
		Connections []connz `json:"connections"`
	}
	readNATSMonitor(t, ctx, monitor, "/connz?limit=1024&state="+state, &page)
	for _, c := range page.Connections {
		if c.Name == name {
			return c, true
		}
	}
	return connz{}, false
}

// subscription is what the server's /subsz says of one subscription: the id of the connection that
// holds it.
type subscription struct {
	Cid uint64 `json:"cid"`
}

// calloutSubscriptions is every subscription the server's /subsz lists that a message on
// calloutSubject reaches, the replicas' queue subscriptions among them. ctx bounds the read, as it
// bounds connection's.
func calloutSubscriptions(t *testing.T, ctx context.Context, monitor string) []subscription {
	t.Helper()
	var page struct {
		Subscriptions []subscription `json:"subscriptions_list"`
	}
	readNATSMonitor(t, ctx, monitor, "/subsz?subs=1&limit=1024&test="+url.QueryEscape(calloutSubject), &page)
	return page.Subscriptions
}

// requireSubscriptionListed requires the server's /subsz to list a subscription to calloutSubject
// held by the connection cid, the replica name, and cid to be no zero id. It reads the real server
// in every run, so the read awaitSubscriptionGone waits on is shown to see the replica's
// subscription: a read that listed none, from a field decoded under another name or a zero id,
// would pass that wait at once and let the race it closes back in.
func requireSubscriptionListed(t *testing.T, ctx context.Context, monitor, name string, cid uint64) {
	t.Helper()
	require.NotZero(t, cid, "the server's /connz names %s with no connection id", name)
	subs := calloutSubscriptions(t, ctx, monitor)
	require.True(t, slices.ContainsFunc(subs, func(s subscription) bool { return s.Cid == cid }),
		"the server's /subsz lists no subscription to %s held by %s (cid %d): %v", calloutSubject, name, cid, subs)
}

// awaitSubscriptionGone waits until the server's /subsz lists no subscription to calloutSubject
// held by the connection cid, the replica name. nats-server saves a closed connection's record (on
// a goroutine it starts as it marks the connection closed) before it removes the connection's
// subscriptions from its account (v2.15.1 server/client.go closeConnection, clearAccountSubs), so
// a replica can be among the closed connections while its queue subscription still takes requests;
// a client sent then would be routed to it. ctx bounds each read, as it bounds connection's.
func awaitSubscriptionGone(t *testing.T, ctx context.Context, monitor, name string, cid uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to drop %s's subscription to %s", name, calloutSubject), func() ([]subscription, bool) {
		subs := calloutSubscriptions(t, ctx, monitor)
		return subs, !slices.ContainsFunc(subs, func(s subscription) bool { return s.Cid == cid })
	})
}

// TestTheHangWaitsForTheServerToDropTheReplicasSubscription is the control of the hang's two reads
// of /subsz, which no real server's timing can show: a monitor whose /subsz lists replica A's
// subscription beside B's for three reads, as a server lists it before the hang and while A's
// record is among the closed connections, and B's alone after. requireSubscriptionListed passes on
// the first read, and awaitSubscriptionGone returns at the first read that lists B's subscription
// alone, and not before it. The monitor is an http.Server of its own on a loopback listener, not an
// httptest.Server, whose Close would close http.DefaultTransport's idle connections under the
// package's other tests.
func TestTheHangWaitsForTheServerToDropTheReplicasSubscription(t *testing.T) {
	t.Parallel()
	const replicaACid, replicaBCid, listedReads = 7, 9, 3
	var reads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/subsz", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("test") != calloutSubject || r.URL.Query().Get("subs") != "1" {
			http.Error(w, "the read names no test of the callout subject with its subscriptions: "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		subs := fmt.Sprintf(`[{"cid":%d}]`, replicaBCid)
		if reads.Add(1) <= listedReads {
			subs = fmt.Sprintf(`[{"cid":%d},{"cid":%d}]`, replicaACid, replicaBCid)
		}
		_, _ = io.WriteString(w, `{"subscriptions_list":`+subs+`}`)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: time.Minute}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	monitor := "http://" + listener.Addr().String()

	requireSubscriptionListed(t, testwait.Context(t), monitor, replicaA, replicaACid)
	awaitSubscriptionGone(t, testwait.Context(t), monitor, replicaA, replicaACid)
	require.Equal(t, int64(listedReads+1), reads.Load(),
		"the reads of /subsz ended after %d, want %d: the check before the hang, then the wait until the first read listing only replica B's subscription (cid %d)", reads.Load(), listedReads+1, replicaBCid)
}

func pingSettings(t *testing.T, config string) *natsserver.Options {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	return opts
}

// shortPings changes the speed of the wire test without changing its missed-ping limit.
// Each caller checks the rendered policy before replacing the timer interval.
func shortPings(t *testing.T, config string) string {
	t.Helper()
	const interval = "\nping_interval: \"20s\"\n"
	before, after, found := strings.Cut(config, interval)
	require.True(t, found, "the rendered client ping interval must be present")
	return before + "\nping_interval: \"1s\"\n" + after
}

func awaitStaleConnection(t *testing.T, ctx context.Context, monitor, name string) {
	t.Helper()
	closed := testwait.Until(t, "the broker to record the closure of "+name, func() (connz, bool) {
		return connection(t, ctx, monitor, "closed", name)
	})
	require.Equal(t, staleConnection, closed.Reason, "%s must be closed by the ping timer", name)
}

func TestAHungReplicaLeavesTheCalloutsQueueGroup(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	opts := pingSettings(t, config)
	require.Equal(t, 20*time.Second, opts.PingInterval)
	require.Equal(t, 2, opts.MaxPingsOut)
	server := testnats.StartRelease(t, shortPings(t, config), testnats.ReleaseOptions{Monitor: true})
	rig.connectService(t, server.URL, calloutQueue, natsgo.Name("example-replica-b"))
	proxy, cid := startPingReplica(t, rig, server)
	proxy.Freeze()

	ctx := testwait.Context(t)
	awaitStaleConnection(t, ctx, server.MonitorURL, replicaA)
	awaitSubscriptionGone(t, ctx, server.MonitorURL, replicaA, cid)
	for i := range clientsAfterTheHang {
		conn, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
		require.NoError(t, err, "client %d after replica A left", i)
		conn.Close()
	}
	rig.requireRequests(t, clientsAfterTheHang, "the healthy replica answered every client")
}

// With the default ping interval, a client's callout can time out with the stalled
// replica still subscribed. Give the queue only that replica for the probe so routing
// to a healthy replica cannot hide the refusal.
func TestWithoutThePingLinesAHungReplicaKeepsItsPlace(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	without, found := strings.CutSuffix(config, calloutPingLines)
	require.True(t, found, "the control must remove the rendered ping settings")
	server := testnats.StartRelease(t, without, testnats.ReleaseOptions{Monitor: true})
	var settings natsserver.Varz
	readNATSMonitor(t, testwait.Context(t), server.MonitorURL, "/varz", &settings)
	require.Equal(t, 2*time.Minute, settings.PingInterval, "without the pin the broker uses its default")
	proxy, cid := startPingReplica(t, rig, server)
	proxy.Freeze()

	_, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
	require.ErrorIs(t, err, natsgo.ErrAuthorization)
	requireSubscriptionListed(t, testwait.Context(t), server.MonitorURL, replicaA, cid)
}

// The second server ping shows the connection survives the first missed ping. Counting pings
// avoids making a test goroutine wake and write a PONG before the broker's next timer tick.
func TestAClientStaysConnectedAfterOneUnansweredPing(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	opts := pingSettings(t, config)
	require.Greater(t, opts.PingInterval, 15*time.Second)
	require.Equal(t, 2, opts.MaxPingsOut)
	server := testnats.StartRelease(t, shortPings(t, config), testnats.ReleaseOptions{})
	wire := stalledClientWire(t, server.URL, rig.staticSeed)
	for i := range 2 {
		line, err := wire.ReadString('\n')
		require.NoError(t, err, "read ping %d", i+1)
		require.Equal(t, "PING\r\n", line)
	}
}

func TestAClientWithTwoUnansweredPingsIsClosed(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	require.Equal(t, 2, pingSettings(t, config).MaxPingsOut)
	server := testnats.StartRelease(t, shortPings(t, config), testnats.ReleaseOptions{Monitor: true})
	wire := stalledClientWire(t, server.URL, rig.staticSeed)
	for i := range 2 {
		line, err := wire.ReadString('\n')
		require.NoError(t, err, "read unanswered ping %d", i+1)
		require.Equal(t, "PING\r\n", line, "unanswered ping %d", i+1)
	}
	// There is no third ping. The next timer firing closes the connection instead.
	line, err := wire.ReadString('\n')
	if err == nil {
		require.True(t, strings.HasPrefix(line, "-ERR "), "want stale closure, got %q", line)
	} else {
		require.ErrorIs(t, err, io.EOF)
	}
	awaitStaleConnection(t, testwait.Context(t), server.MonitorURL, stalledClient)
}
