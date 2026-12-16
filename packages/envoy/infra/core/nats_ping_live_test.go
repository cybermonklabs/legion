//go:build natslive

package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests in this file run the callout's ping lines (calloutPingLines: ping_interval 20 s,
// ping_max 2) on the hub's image (testnats.HubImage) against a connection behind a testnats.Proxy
// the test freezes: the server sees a connection that answers nothing, not one that closed.
//
// Two of them hang a replica of a test auth service. Two replicas answer in one queue group, as the
// auth service runs its replicas (dispatch://INFRA-840), and replica A is behind the proxy.
// nats-server sends each authorization request to one member of the group. The hung-replica tests
// set the server's authorization timeout from the test's deadline (withTestAuthorizationTimeout),
// since what they measure is where the server routes a request, not how fast a loaded runner lets a
// client's CONNECT arrive. So while A keeps its place, each client the server routes to A is
// refused at the server's first PING, 2 to 2.4 s after its CONNECT, which nats.go's handshake reads
// as an error (core/nats_callout.go says why no setting moves that PING).
//
// The other two freeze a keyed client for 15 s, as a client whose event loop blocks, and then let
// it go on. They set the server's authorization timeout the same way, since the client's one
// connect is not what they measure either.
//
// Each of the four builds a rig of its own (newCalloutRig), so the four run beside each other.

const (
	// calloutQueue is the queue group both replicas answer authorization requests in.
	calloutQueue = "example-auth-service"
	// calloutSubject is the subject nats-server sends its authorization requests on, which every
	// replica of the auth service subscribes to (calloutRig.connectService).
	calloutSubject = "$SYS.REQ.USER.AUTH"
	// replicaA is the name of the replica that hangs, as the server's /connz lists it.
	replicaA = "example-replica-a"
	// hungReplicaDeadline is how long after the hang the test waits for the server to close A.
	// With ping_interval 20 s and ping_max 2 the server closes a replica that hangs 40 to 80 s
	// later: 2 to 3 intervals if it sent nothing in the interval before, 3 to 4 if it sent data up
	// to the hang (core/nats_callout.go calloutPingLines). With the defaults it is 4 to 8 minutes.
	hungReplicaDeadline = 81 * time.Second
	// clientsAfterTheHang is how many clients connect once A is closed or the deadline has passed.
	// With A still in the group, each goes to A with even odds, so all of them reaching B by chance
	// is a one-in-a-million event.
	clientsAfterTheHang = 20
	// clientStall is how long the stalled client answers nothing: longer than the 6 to 9 s in which
	// 3 s pings close an idle client, and shorter than the 40 s 20 s pings tolerate.
	clientStall = 15 * time.Second
	// stalledClient is the name of the stalled client, as the server's /connz lists it.
	stalledClient = "example-stalled-client"
	// staleConnection is the reason nats-server's /connz gives a connection its ping timer closed
	// (server/client.go:5987-5991 closes it as StaleConnection, which monitor.go:2659-2660 names).
	staleConnection = "Stale Connection"
)

// startHubOn runs the hub's image on config with its monitoring port open, on config itself
// rather than on a configuration a probe could read and then again on config (calloutRig.startOn
// says why). It returns the client URL and the monitoring endpoint.
func startHubOn(t *testing.T, config string) (uri, monitor string) {
	t.Helper()
	ctr, uri := testnats.StartImageReady(t, testnats.HubImage, config, []string{"-js", "-m", "8222"})
	monitor, err := ctr.PortEndpoint(context.Background(), "8222/tcp", "http")
	require.NoError(t, err)
	return uri, monitor
}

// hangOutcome is what a hung replica left: whether the server closed A within hungReplicaDeadline
// of the hang, by the close time the server itself records for A, how long after the hang that
// was (0 when the server had not closed A when the test stopped waiting), the errors of the
// clients that connected afterwards that the server refused, and how many of those clients'
// authorization requests replica B answered.
type hangOutcome struct {
	closedWithin bool
	closedAfter  time.Duration
	refused      []error
	answeredByB  int64
}

// hangAReplica runs the hub's image on config with the authorization timeout set from the test's
// deadline (withTestAuthorizationTimeout), rig's authorization rendered, starts replicas A (through
// a testnats.Proxy) and B in the callout's queue group as rig's service user, freezes A for good,
// waits up to hungReplicaDeadline for the server to close A, judges that by the close time the
// server records for A rather than by when a read of /connz returned, and, once the server has
// closed A, waits for A's subscription to leave the server's subscriptions to the callout subject
// (awaitSubscriptionGone), whose read it first requires to list that subscription before the hang
// (requireSubscriptionListed). It then connects clientsAfterTheHang clients presenting the admitted
// token, one at a time, each with ConnectSeed's own connect timeout, which the test's deadline
// sets: a client routed to A ends at the server's first PING, not at a client timeout. Before it
// returns it waits for B to have answered each client the server admitted
// (calloutRig.connectService's count). The answering cleanup keeps the service connection open
// until each held callback has returned.
func hangAReplica(t *testing.T, rig *calloutRig, config string) hangOutcome {
	t.Helper()
	uri, monitor := startHubOn(t, withTestAuthorizationTimeout(t, config))
	monitorRead := testwait.Context(t)
	answeredByB := rig.connectService(t, uri, calloutQueue, 0, natsgo.Name("example-replica-b"))
	proxy := testnats.StartProxy(t, uri)
	rig.connectService(t, proxy.URL(), calloutQueue, 0, natsgo.Name(replicaA))
	opened, listed := connection(t, monitorRead, monitor, "open", replicaA)
	require.True(t, listed, "the server does not list replica A before the hang")
	requireSubscriptionListed(t, monitorRead, monitor, replicaA, opened.Cid)

	proxy.Freeze()
	hung := time.Now()
	for listed && time.Since(hung) < hungReplicaDeadline {
		// A wait for an outside server: nats-server's own ping timer in its container, whose 81 s bound is the test's subject.
		time.Sleep(250 * time.Millisecond)
		_, listed = connection(t, monitorRead, monitor, "open", replicaA)
	}
	// The server saves a closed connection's record after it closes it, and a read still listing A
	// can answer late on a loaded runner, so A may have closed since the last read. The closed list
	// is read first; where it lacks A and the open list has lost A too, the test waits for the
	// record.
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
	before := answeredByB.Load()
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
	outcome.answeredByB = testwait.Until(t, fmt.Sprintf("replica B to answer each of the %d clients the server admitted", admitted), func() (int64, bool) {
		answered := answeredByB.Load() - before
		return answered, answered >= admitted
	})
	return outcome
}

// withTestAuthorizationTimeout is config with the authorization block's timeout set to the time
// left to the test's give-up (testwait.GiveUpAt), in whole seconds rounded up, in place of the
// server's default 2 s, which the callout block keeps (core/nats_callout.go): that timeout bounds
// both how soon a client's CONNECT must arrive after the server accepts it (server/server.go
// createClient's auth timer) and how long the server waits for the callout's answer, and neither is
// what these tests measure. Under -timeout 0, whose waits have no end, config keeps the default.
func withTestAuthorizationTimeout(t *testing.T, config string) string {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return config
	}
	const block = "authorization {\n"
	require.Equal(t, 1, strings.Count(config, block), "the configuration does not hold one authorization block:\n%s", config)
	require.NotRegexp(t, `(?m)^  timeout:`, config, "the authorization block sets a timeout of its own")
	seconds := int64(math.Ceil(time.Until(end).Seconds()))
	return strings.Replace(config, block, block+"  timeout: "+strconv.FormatInt(seconds, 10)+"\n", 1)
}

// stallOutcome is what a 15 s stall left a client: whether its connection is still the one it
// opened (a round trip on it completes, and the server lists it), and the reason the server gave
// for closing it, "" when it did not.
type stallOutcome struct {
	kept   bool
	closed string
}

// stallAClient runs the hub's image on config with the authorization timeout set from the test's
// deadline (withTestAuthorizationTimeout), since the one connect it makes through the proxy is not
// sent again and the server's 2 s from accept to CONNECT is not what the stall tests measure, and
// connects rig's static user through a testnats.Proxy, which it freezes for clientStall and then
// restores. The round trip after the restore waits on the test's deadline: ConnectSeed sets
// NoReconnect, so a connection the server closed during the stall fails it at once.
func stallAClient(t *testing.T, rig *calloutRig, config string) stallOutcome {
	t.Helper()
	uri, monitor := startHubOn(t, withTestAuthorizationTimeout(t, config))
	monitorRead := testwait.Context(t)
	connectWhenUp(t, uri, rig.staticSeed).Close()
	proxy := testnats.StartProxy(t, uri)
	conn, err := testnats.ConnectSeed(t, proxy.URL(), rig.staticSeed, natsgo.Name(stalledClient))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	_, listed := connection(t, monitorRead, monitor, "open", stalledClient)
	require.True(t, listed, "the server does not list the client before the stall")

	proxy.Freeze()
	// A span of time that is the test's subject: the 15 s stall against the rendered ping tolerance.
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

// connz is what the server's /connz says of one connection: its id, its name, the reason the server
// gives for closing it ("" for an open one) and, for a closed one, when the server closed it.
type connz struct {
	Cid    uint64    `json:"cid"`
	Name   string    `json:"name"`
	Reason string    `json:"reason"`
	Stop   time.Time `json:"stop"`
}

// connection finds the connection named name among the server's /connz in state, open or closed,
// and whether the server lists it. ctx bounds the read, the caller's testwait.Context: the test's
// deadline, which also names a /connz that never answers. A server on a loaded runner answers late,
// and how late is not what these tests measure.
func connection(t *testing.T, ctx context.Context, monitor, state, name string) (connz, bool) {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/connz?limit=1024&state="+state, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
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

// renderedWithPing is rig's authorization rendered with its callout, which ends with the ping lines
// the tests in this file measure.
func renderedWithPing(t *testing.T, rig *calloutRig) string {
	t.Helper()
	config := rig.render(t, true)
	require.True(t, strings.HasSuffix(config, calloutPingLines), "the rendered block does not end with the ping lines:\n%s", config)
	return config
}

// TestAHungReplicaLeavesTheCalloutsQueueGroup (t-c-22): on the rendered block, which sets
// ping_interval 20 s and ping_max 2 beside the callout, the server closes the hung replica within
// 81 s, and every client that connects afterwards is admitted, each by replica B, the replica left:
// B answered every one of their authorization requests.
func TestAHungReplicaLeavesTheCalloutsQueueGroup(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	outcome := hangAReplica(t, rig, renderedWithPing(t, rig))
	require.True(t, outcome.closedWithin, "the server did not close the hung replica %s within %s of the hang (closed after %s; 0 is not closed)", replicaA, hungReplicaDeadline, outcome.closedAfter)
	require.Empty(t, outcome.refused, "%d of %d clients were refused after the hung replica should have left the queue group", len(outcome.refused), clientsAfterTheHang)
	require.Equal(t, int64(clientsAfterTheHang), outcome.answeredByB, "replica B answered %d of the %d clients' authorization requests", outcome.answeredByB, clientsAfterTheHang)
}

// TestWithoutThePingLinesAHungReplicaKeepsItsPlace is the control, which shows the test above can
// fail: the same block without the ping lines, so the server's defaults (ping_interval 2 minutes,
// ping_max 2) hold. The server has not closed the hung replica when the deadline passes, and at
// least one client after it is refused, routed to the replica that answers nothing: by nats.go's
// handshake on the server's first PING, or, under -timeout 0, which keeps the server's 2 s
// authorization timeout (withTestAuthorizationTimeout), at that timeout if it comes first.
func TestWithoutThePingLinesAHungReplicaKeepsItsPlace(t *testing.T) {
	t.Parallel()
	rig := newCalloutRig(t, false)
	without := strings.TrimSuffix(renderedWithPing(t, rig), calloutPingLines)
	require.NotContains(t, without, "ping_interval")
	outcome := hangAReplica(t, rig, without)
	require.False(t, outcome.closedWithin, "the server closed the hung replica %s %s after the hang with its default ping settings, within %s", replicaA, outcome.closedAfter, hungReplicaDeadline)
	require.NotEmpty(t, outcome.refused, "no client was routed to the hung replica")
	for _, err := range outcome.refused {
		require.True(t, errors.Is(err, natsgo.ErrAuthorization) || strings.Contains(err.Error(), "PING"), "a refusal other than the first PING or the authorization timeout: %v", err)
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
