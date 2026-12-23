//go:build natslive

package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	calloutQueue        = "example-auth-service"
	calloutSubject      = "$SYS.REQ.USER.AUTH"
	replicaA            = "example-replica-a"
	hungReplicaDeadline = 81 * time.Second
	clientsAfterTheHang = 20
	clientStall         = 15 * time.Second
	stalledClient       = "example-stalled-client"
	staleConnection     = "Stale Connection"
)

func startHubOn(t *testing.T, config string) (uri, monitor string) {
	t.Helper()
	ctr, uri := testnats.StartImageReady(t, testnats.HubImage, config, []string{"-js", "-m", "8222"})
	monitor, err := ctr.PortEndpoint(context.Background(), "8222/tcp", "http")
	require.NoError(t, err)
	return uri, monitor
}

type hangOutcome struct {
	closedWithin bool
	closedAfter  time.Duration
	refused      []error
}

func hangAReplica(t *testing.T, rig *calloutRig, config string) hangOutcome {
	t.Helper()
	uri, monitor := startHubOn(t, config)
	monitorRead := testwait.Context(t)
	rig.connectService(t, uri, calloutQueue, 0, natsgo.Name("example-replica-b"))
	proxy := testnats.StartProxy(t, uri)
	rig.connectService(t, proxy.URL(), calloutQueue, 0, natsgo.Name(replicaA))
	opened, listed := connection(t, monitorRead, monitor, "open", replicaA)
	require.True(t, listed, "the server does not list replica A before the hang")
	requireSubscriptionListed(t, monitorRead, monitor, replicaA, opened.Cid)

	proxy.Freeze()
	hung := time.Now()
	for listed && time.Since(hung) < hungReplicaDeadline {
		time.Sleep(250 * time.Millisecond)
		_, listed = connection(t, monitorRead, monitor, "open", replicaA)
	}
	closed, found := connection(t, monitorRead, monitor, "closed", replicaA)
	if !found {
		if _, open := connection(t, monitorRead, monitor, "open", replicaA); !open {
			closed = testwait.Until(t, fmt.Sprintf("the server's record of %s among its closed connections", replicaA), func() (connz, bool) {
				return connection(t, monitorRead, monitor, "closed", replicaA)
			})
			found = true
		}
	}
	var outcome hangOutcome
	if found {
		require.False(t, closed.Stop.IsZero(), "the server's record of %s among its closed connections names no close time", replicaA)
		outcome.closedAfter = closed.Stop.Sub(hung)
		outcome.closedWithin = outcome.closedAfter <= hungReplicaDeadline
		t.Logf("the server closed %s %s after the hang, as %q", replicaA, outcome.closedAfter.Round(100*time.Millisecond), closed.Reason)
		awaitSubscriptionGone(t, monitorRead, monitor, replicaA, opened.Cid)
	} else {
		t.Logf("the server still listed %s %s after the hang", replicaA, time.Since(hung).Round(100*time.Millisecond))
	}
	before := rig.requests.Load()
	admitted := int64(0)
	for i := range clientsAfterTheHang {
		start := time.Now()
		conn, err := testnats.ConnectSeed(t, uri, "", natsgo.Token(sessionToken))
		if err != nil {
			t.Logf("client %d refused after %s: %v", i, time.Since(start).Round(100*time.Millisecond), err)
			outcome.refused = append(outcome.refused, err)
			continue
		}
		admitted++
		conn.Close()
	}
	rig.awaitAnswers(t, before+admitted, "replica B answered each client the server admitted")
	return outcome
}

type stallOutcome struct {
	kept   bool
	closed string
}

func stallAClient(t *testing.T, rig *calloutRig, config string) stallOutcome {
	t.Helper()
	uri, monitor := startHubOn(t, config)
	monitorRead := testwait.Context(t)
	connectWhenUp(t, uri, rig.staticSeed).Close()
	proxy := testnats.StartProxy(t, uri)
	conn, err := testnats.ConnectSeed(t, proxy.URL(), rig.staticSeed, natsgo.Name(stalledClient))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	_, listed := connection(t, monitorRead, monitor, "open", stalledClient)
	require.True(t, listed, "the server does not list the client before the stall")

	proxy.Freeze()
	time.Sleep(clientStall)
	proxy.Restore()
	err = conn.FlushWithContext(testnats.Context(t))
	_, listed = connection(t, monitorRead, monitor, "open", stalledClient)
	var outcome stallOutcome
	outcome.kept = err == nil && !conn.IsClosed() && listed
	closed, _ := connection(t, monitorRead, monitor, "closed", stalledClient)
	outcome.closed = closed.Reason
	t.Logf("after a %s stall: round trip %v, connection closed by the client %v, listed by the server %v, closed by the server as %q",
		clientStall, err, conn.IsClosed(), listed, outcome.closed)
	return outcome
}

type connz struct {
	Cid    uint64    `json:"cid"`
	Name   string    `json:"name"`
	Reason string    `json:"reason"`
	Stop   time.Time `json:"stop"`
}

func connection(t *testing.T, ctx context.Context, monitor, state, name string) (connz, bool) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/connz?limit=1024&state="+state, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close the monitoring response: %v", err)
		}
	}()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	var page struct {
		Connections []connz `json:"connections"`
	}
	require.NoError(t, json.Unmarshal(body, &page), "%s", body)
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
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/subsz?subs=1&limit=1024&test="+url.QueryEscape(calloutSubject), nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	var page struct {
		Subscriptions []subscription `json:"subscriptions_list"`
	}
	require.NoError(t, json.Unmarshal(body, &page), "%s", body)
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

func renderedWithPing(t *testing.T, rig *calloutRig) string {
	t.Helper()
	config := rig.render(t, true)
	require.True(t, strings.HasSuffix(config, calloutPingLines), "the rendered block does not end with the ping lines:\n%s", config)
	return config
}

// TestAHungReplicaLeavesTheCalloutsQueueGroup (t-c-22): on the rendered block, which sets
// ping_interval 20 s and ping_max 2 beside the callout, the server closes the hung replica within
// 81 s, and every client that connects afterwards is admitted, by the replica left.
func TestAHungReplicaLeavesTheCalloutsQueueGroup(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	outcome := hangAReplica(t, rig, renderedWithPing(t, rig))
	require.True(t, outcome.closedWithin, "the server did not close the hung replica %s within %s of the hang (closed after %s; 0 is not closed)", replicaA, hungReplicaDeadline, outcome.closedAfter)
	require.Empty(t, outcome.refused, "%d of %d clients were refused after the hung replica should have left the queue group", len(outcome.refused), clientsAfterTheHang)
}

// TestWithoutThePingLinesAHungReplicaKeepsItsPlace is the control, which shows the test above can
// fail: the same block without the ping lines, so the server's defaults (ping_interval 2 minutes,
// ping_max 2) hold. The server has not closed the hung replica when the deadline passes, and at
// least one client after it is refused, routed to the replica that answers nothing: at the 2 s
// authorization timeout, since the nats.go this module pins answers the server's first PING and
// keeps waiting (nats-io/nats.go#2301).
func TestWithoutThePingLinesAHungReplicaKeepsItsPlace(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	without := strings.TrimSuffix(renderedWithPing(t, rig), calloutPingLines)
	require.NotContains(t, without, "ping_interval")
	outcome := hangAReplica(t, rig, without)
	require.False(t, outcome.closedWithin, "the server closed the hung replica %s %s after the hang with its default ping settings, within %s", replicaA, outcome.closedAfter, hungReplicaDeadline)
	require.NotEmpty(t, outcome.refused, "no client was routed to the hung replica")
	for _, err := range outcome.refused {
		require.True(t, errors.Is(err, natsgo.ErrAuthorization) || strings.Contains(err.Error(), "PING"), "a refusal other than the authorization timeout: %v", err)
	}
}

// TestAClientThatStallsFifteenSecondsStaysConnected: on the rendered block, a client whose event
// loop blocks for 15 s, as envoy-client's 10 s Bun.spawnSync can, keeps its connection. The server
// pings it every 20 s and closes it only after two PINGs go unanswered, so it tolerates any stall
// shorter than 40 s.
func TestAClientThatStallsFifteenSecondsStaysConnected(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	outcome := stallAClient(t, rig, renderedWithPing(t, rig))
	require.True(t, outcome.kept, "a client that stalled %s lost its connection (closed by the server as %q)", clientStall, outcome.closed)
}

// TestWithThreeSecondPingsAStalledClientIsClosed is the control, which shows the test above can
// fail: the same block with ping_interval 3 s, the value this change first proposed. The server
// closes the stalled client 6 to 9 s into the stall, and closes it as stale, by its ping timer, not
// for any other reason.
func TestWithThreeSecondPingsAStalledClientIsClosed(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	config := renderedWithPing(t, rig)
	threeSeconds := strings.Replace(config, "\nping_interval: \"20s\"\n", "\nping_interval: \"3s\"\n", 1)
	require.Contains(t, threeSeconds, "\nping_interval: \"3s\"\n")
	outcome := stallAClient(t, rig, threeSeconds)
	require.False(t, outcome.kept, "a client that stalled %s kept its connection with 3 s pings", clientStall)
	require.Equal(t, staleConnection, outcome.closed, "the server closed the stalled client, but not by its ping timer")
}
