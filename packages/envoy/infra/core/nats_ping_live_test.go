//go:build natslive

package core_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	calloutQueue        = "example-auth-service"
	calloutSubject      = "$SYS.REQ.USER.AUTH"
	replicaA            = "example-replica-a"
	clientsAfterTheHang = 20
	stalledClient       = "example-stalled-client"
	staleConnection     = "Stale Connection"
)

func startPingReplica(t *testing.T, rig *calloutRig, server *releaseServer) (*testnats.Proxy, uint64) {
	t.Helper()
	proxy := testnats.StartProxy(t, server.URL)
	rig.connectService(t, proxy.URL(), calloutQueue, natsgo.Name(replicaA))
	ctx := testwait.Context(t)
	opened, listed := connection(t, ctx, server.MonitorURL, "open", replicaA)
	require.True(t, listed, "the broker does not list replica A before the hang")
	requireSubscriptionListed(t, ctx, server.MonitorURL, replicaA, opened.Cid)
	return proxy, opened.Cid
}

func stalledClientWire(t *testing.T, uri, seed string) (net.Conn, *bufio.Reader) {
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
	awaitWirePong(t, conn, reader)
	return conn, reader
}

func awaitWirePong(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		if line == "PONG\r\n" {
			return
		}
		require.Equal(t, "PING\r\n", line, "while waiting for PONG")
		_, err = io.WriteString(conn, "PONG\r\n")
		require.NoError(t, err)
	}
}

func readNATSMonitor(t *testing.T, ctx context.Context, monitor, path string, out any) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close the monitoring response: %v", err)
		}
	}()
	require.Equal(t, http.StatusOK, response.StatusCode, "%s", path)
	require.NoError(t, json.NewDecoder(response.Body).Decode(out), "%s", path)
}

type connz struct {
	Cid     uint64 `json:"cid"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
	OutMsgs int64  `json:"out_msgs"`
}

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

type subscription struct {
	Cid uint64 `json:"cid"`
}

func calloutSubscriptions(t *testing.T, ctx context.Context, monitor string) []subscription {
	t.Helper()
	var page struct {
		Subscriptions []subscription `json:"subscriptions_list"`
	}
	readNATSMonitor(t, ctx, monitor, "/subsz?subs=1&limit=1024&test="+url.QueryEscape(calloutSubject), &page)
	return page.Subscriptions
}

func requireSubscriptionListed(t *testing.T, ctx context.Context, monitor, name string, cid uint64) {
	t.Helper()
	require.NotZero(t, cid, "the server's /connz names %s with no connection id", name)
	subs := calloutSubscriptions(t, ctx, monitor)
	require.True(t, slices.ContainsFunc(subs, func(s subscription) bool { return s.Cid == cid }),
		"the server's /subsz lists no subscription to %s held by %s (cid %d): %v", calloutSubject, name, cid, subs)
}

func awaitSubscriptionGone(t *testing.T, ctx context.Context, monitor, name string, cid uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server to drop %s's subscription to %s", name, calloutSubject), func() ([]subscription, bool) {
		subs := calloutSubscriptions(t, ctx, monitor)
		return subs, !slices.ContainsFunc(subs, func(s subscription) bool { return s.Cid == cid })
	})
}

func pingSettings(t *testing.T, config string) *natsserver.Options {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	return opts
}

func shortPings(t *testing.T, config string) string {
	t.Helper()
	const interval = "\nping_interval: \"20s\"\n"
	before, after, found := strings.Cut(config, interval)
	require.True(t, found, "the rendered client ping interval must be present")
	return before + "\nping_interval: \"1s\"\n" + after
}

func withTestAuthorizationTimeout(t *testing.T, config string) string {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return config
	}
	left := time.Until(end)
	require.Positive(t, left, "time left to start the authorization fixture")
	const renderedTimeout = "\n  timeout: 2\n}\n"
	require.Equal(t, 1, strings.Count(config, renderedTimeout), "the authorization block must contain one rendered timeout")
	seconds := int64(math.Ceil(left.Seconds()))
	return strings.Replace(config, renderedTimeout, fmt.Sprintf("\n  timeout: %d\n}\n", seconds), 1)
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
	server := startRelease(t, withTestAuthorizationTimeout(t, shortPings(t, config)), "")
	answeredByB := rig.connectService(t, server.URL, calloutQueue, natsgo.Name("example-replica-b"))
	proxy, cid := startPingReplica(t, rig, server)
	proxy.Freeze()

	ctx := testwait.Context(t)
	awaitStaleConnection(t, ctx, server.MonitorURL, replicaA)
	awaitSubscriptionGone(t, ctx, server.MonitorURL, replicaA, cid)
	before := answeredByB.Load()
	for i := range clientsAfterTheHang {
		conn, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
		require.NoError(t, err, "client %d after replica A left", i)
		conn.Close()
	}
	answered := testwait.Until(t, "replica B to answer the admitted clients", func() (int64, bool) {
		count := answeredByB.Load() - before
		return count, count >= clientsAfterTheHang
	})
	require.EqualValues(t, clientsAfterTheHang, answered)
}

func TestWithoutThePingLinesAHungReplicaKeepsItsPlace(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	without, found := strings.CutSuffix(config, calloutPingLines)
	require.True(t, found, "the control must remove the rendered ping settings")
	server := startRelease(t, withTestAuthorizationTimeout(t, without), "")
	ctx := testwait.Context(t)
	var settings natsserver.Varz
	readNATSMonitor(t, ctx, server.MonitorURL, "/varz", &settings)
	require.Equal(t, 2*time.Minute, settings.PingInterval, "without the pin the broker uses its default")
	proxy, cid := startPingReplica(t, rig, server)
	proxy.Freeze()

	if _, bounded := ctx.Deadline(); bounded {
		cancelPendingAuthorization(t, ctx, server, cid)
	} else {
		conn, err := testnats.ConnectSeed(t, server.URL, "", natsgo.Token(sessionToken))
		if conn != nil {
			conn.Close()
		}
		require.ErrorIs(t, err, natsgo.ErrAuthorization)
	}
	requireSubscriptionListed(t, ctx, server.MonitorURL, replicaA, cid)
}

func cancelPendingAuthorization(t *testing.T, ctx context.Context, server *releaseServer, cid uint64) {
	t.Helper()
	before, listed := connection(t, ctx, server.MonitorURL, "open", replicaA)
	require.True(t, listed, "the broker still lists the hung replica")
	require.Equal(t, cid, before.Cid)
	probe := testnats.StartProxy(t, server.URL)
	result := make(chan error, 1)
	go func() {
		conn, err := testnats.ConnectSeed(t, probe.URL(), "", natsgo.Token(sessionToken))
		if conn != nil {
			conn.Close()
		}
		result <- err
	}()
	testwait.Until(t, "the broker to send the authorization request to the hung replica", func() (connz, bool) {
		select {
		case err := <-result:
			t.Fatalf("client authorization ended before the request reached the hung replica: %v", err)
		default:
		}
		now, open := connection(t, ctx, server.MonitorURL, "open", replicaA)
		return now, open && now.Cid == cid && now.OutMsgs > before.OutMsgs
	})
	select {
	case err := <-result:
		t.Fatalf("client authorization ended while the hung replica held the request: %v", err)
	default:
	}
	probe.Cut()
	require.Error(t, testwait.Receive(t, "the pending client to exit after its connection closes", result))
}

func TestAClientStaysConnectedAfterOneUnansweredPing(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	opts := pingSettings(t, config)
	require.Greater(t, opts.PingInterval, 15*time.Second)
	require.Equal(t, 2, opts.MaxPingsOut)
	server := startRelease(t, withTestAuthorizationTimeout(t, shortPings(t, config)), "")
	conn, wire := stalledClientWire(t, server.URL, rig.staticSeed)
	ctx := testwait.Context(t)
	before, open := connection(t, ctx, server.MonitorURL, "open", stalledClient)
	require.True(t, open, "the broker lists the stalled client before the missed ping")
	require.NotZero(t, before.Cid)
	for i := range 2 {
		line, err := wire.ReadString('\n')
		require.NoError(t, err, "read ping %d", i+1)
		require.Equal(t, "PING\r\n", line)
	}
	_, err := io.WriteString(conn, "PONG\r\nPING\r\n")
	require.NoError(t, err, "resume the client after it missed one ping")
	awaitWirePong(t, conn, wire)
	after, open := connection(t, ctx, server.MonitorURL, "open", stalledClient)
	require.True(t, open, "the broker still lists the client after it resumes")
	require.Equal(t, before.Cid, after.Cid, "the client kept its original connection")
}

func TestAClientWithTwoUnansweredPingsIsClosed(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := rig.render(t, true)
	require.Equal(t, 2, pingSettings(t, config).MaxPingsOut)
	server := startRelease(t, withTestAuthorizationTimeout(t, shortPings(t, config)), "")
	_, wire := stalledClientWire(t, server.URL, rig.staticSeed)
	for i := range 2 {
		line, err := wire.ReadString('\n')
		require.NoError(t, err, "read unanswered ping %d", i+1)
		require.Equal(t, "PING\r\n", line, "unanswered ping %d", i+1)
	}
	line, err := wire.ReadString('\n')
	if err == nil {
		require.True(t, strings.HasPrefix(line, "-ERR "), "want stale closure, got %q", line)
	} else {
		require.ErrorIs(t, err, io.EOF)
	}
	awaitStaleConnection(t, testwait.Context(t), server.MonitorURL, stalledClient)
}
