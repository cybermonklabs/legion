//go:build natslive

package gcp_test

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The busy-route verdict compares two facts: the burst drains, or a server closes the route.
// nats-server pings routes on every tick even while data flows. A PING queued behind the burst
// cannot be answered until the burst drains. Without the pin, A's shortened top-level ping closes
// the route after five unanswered intervals; the pinned route keeps its own 30 s and ping_max 2.
// The proxy's rate makes the crossing a real race with that production timer.
const (
	// 384 messages of 16 KiB take at least 15.5 s at routeRate, allowing the proxy's one-read
	// lead of at most 64 KiB. This exceeds five unpinned ping intervals; the pinned floor is 60 s.
	routeBurst = 384 << 14
	routeRate  = 400_000
	// routeStaleBound is how long the idle-route control holds a route that carries no burst: the
	// pinned route's own ping floor, 30 s by ping_max 2.
	routeStaleBound = 60 * time.Second
)

// Only A's fixture auth.conf uses these lines. An hour-long write deadline prevents a stalled
// proxy from closing the route for lack of writes instead of exercising the ping under test.
const routePingLines = "ping_interval: \"1s\"\nping_max: 5\nwrite_deadline: \"1h\"\n"

// routeClosed is nats-server's line for a route it closed, with the reason and the peer's server
// name. From nats-server 2.15.3 the line ends with ", Host: <host>" after the name.
var routeClosed = regexp.MustCompile(`(?m)\[INF\] .* - rid:\d+ - Router connection closed: (.+) - Remote: ([^,\s]+)(?:, Host: \S+)?$`)

// staleReason is the reason nats-server's route close line gives for a route its ping closed.
const staleReason = "Stale Connection"

// closeReasons is the reason of every route to remote that out, a server's log, says it closed, in
// the order the server logged them.
func closeReasons(out, remote string) []string {
	var reasons []string
	for _, m := range routeClosed.FindAllStringSubmatch(out, -1) {
		if m[2] == remote {
			reasons = append(reasons, m[1])
		}
	}
	return reasons
}

// routeClose is one route close a server logged, with when a read of its log first found it.
type routeClose struct {
	reason string
	seen   time.Time
}

// closeLog records only closes after the burst, stamped when the wait first observes them.
type closeLog struct {
	before int
	closes []routeClose
}

func (l *closeLog) read(out, remote string, now time.Time) {
	reasons := closeReasons(out, remote)
	for _, reason := range reasons[l.before+len(l.closes):] {
		l.closes = append(l.closes, routeClose{reason: reason, seen: now})
	}
}

// stale reports whether any of closes is a route the server's ping closed.
func stale(closes []routeClose) bool {
	return slices.ContainsFunc(closes, func(c routeClose) bool { return c.reason == staleReason })
}

// routePinEntry matches one entry of the routes' ping pin in the rendered nats.conf's cluster block.
var routePinEntry = regexp.MustCompile(`"ping_(interval|max)":\s*("30s"|2),?\s*`)

// burstSubject is the subject the burst is published on (routeRig.burst).
const burstSubject = "load.burst"

// routeRig is a route from A to B through a rate-limited proxy, on the rendered route
// configuration it was started with, with B's subscriber and A's publisher connected. closedA and
// closedB read the routes each server closed to the other after the rig began.
type routeRig struct {
	a, b    *hubServer
	pub     *natsgo.Conn
	closedA closeLog
	closedB closeLog
	payload []byte
}

// startRouteRig starts B, then A routing to B through a proxy at routeRate, on natsConf; A takes
// the shortened top-level ping (routePingLines). B names only itself as a peer, so it dials no
// route, and its one route is the one A dials through the proxy, which the rate holds back.
// When deliver is set, B's subscriber takes every message on burstSubject through it, and that
// interest is at A by the time the rig returns; without it no subscriber takes the burst.
func startRouteRig(t *testing.T, r *clusteredHubRender, binary, natsConf string, deliver natsgo.MsgHandler) *routeRig {
	t.Helper()
	ctx := testnats.Context(t)
	host := testport.LoopbackIP().String()
	b := startHubServers(t, "B", host, 1, func(ports []int) []*hubServer {
		b := r.newHubServer(t, r.release+"-1", binary, natsConf, host, ports)
		b.peers = []*hubServer{b}
		return []*hubServer{b}
	})[0]
	proxy := testnats.StartProxy(t, "nats://"+net.JoinHostPort(b.host, strconv.Itoa(b.route)), testnats.ProxyRate(routeRate))
	quick := *r
	quick.authConf = strings.TrimSuffix(r.authConf, calloutPingLines) + routePingLines
	a := startHubServers(t, "A", host, 1, func(ports []int) []*hubServer {
		a := quick.newHubServer(t, r.release+"-0", binary, natsConf, host, ports)
		a.routeURLs = []string{proxy.URL()}
		return []*hubServer{a}
	})[0]
	within(t, "A routes to B", func() error {
		remotes, err := a.routeRemotes()
		if err != nil {
			return err
		}
		if !remotes[b.name] {
			return errors.New("A has no route to B yet")
		}
		return nil
	})

	sub, err := testnats.AwaitConnectSeed(t, b.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(sub.Close)
	// Interest crosses the route in the order B subscribed: the burst's subject first, then the
	// probe, so the probe arriving at B means the burst's interest reached A before it.
	if deliver != nil {
		_, err = sub.Subscribe(burstSubject, deliver)
		require.NoError(t, err)
	}
	var probed atomic.Bool
	_, err = sub.Subscribe("load.probe", func(*natsgo.Msg) { probed.Store(true) })
	require.NoError(t, err)
	require.NoError(t, sub.FlushWithContext(ctx))
	pub, err := testnats.AwaitConnectSeed(t, a.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	within(t, "B's subscriptions reach A", func() error {
		require.NoError(t, pub.Publish("load.probe", nil))
		require.NoError(t, pub.FlushWithContext(ctx))
		if !probed.Load() {
			return errors.New("no probe through yet")
		}
		return nil
	})
	return &routeRig{a: a, b: b, pub: pub, payload: make([]byte, 16<<10),
		closedA: closeLog{before: len(closeReasons(a.proc.Output.String(), b.name))},
		closedB: closeLog{before: len(closeReasons(b.proc.Output.String(), a.name))}}
}

// burst publishes routeBurst bytes on burstSubject at A, and returns once A has read every
// message, so A has queued all the route payload it will send for them.
func (g *routeRig) burst(t *testing.T) {
	t.Helper()
	for range routeBurst / len(g.payload) {
		require.NoError(t, g.pub.Publish(burstSubject, g.payload))
	}
	require.NoError(t, g.pub.FlushWithContext(testnats.Context(t)))
}

// readCloses reads both servers' logs for the routes each closed to the other since the rig began.
func (g *routeRig) readCloses(now time.Time) []routeClose {
	g.closedA.read(g.a.proc.Output.String(), g.b.name, now)
	g.closedB.read(g.b.proc.Output.String(), g.a.name, now)
	return slices.Concat(g.closedA.closes, g.closedB.closes)
}

// drain is how a burst across a busy route ended: the bytes across, the closes a server logged
// before the burst drained, and, for the log, how long it took.
type drain struct {
	crossed int64
	closed  []string
	took    time.Duration
}

// drainARoute sends the burst across a busy route from A to B on natsConf (startRouteRig) and
// waits for its end: the burst drains, a server closes the route as stale, or both servers close
// it. A burst A did not queue for the route fails the row at once, since nothing could drain.
func drainARoute(t *testing.T, r *clusteredHubRender, binary, natsConf string) drain {
	t.Helper()
	var received atomic.Int64
	var drainedAt atomic.Pointer[time.Time]
	rig := startRouteRig(t, r, binary, natsConf, func(m *natsgo.Msg) {
		size := int64(len(m.Data))
		if received.Load()+size >= routeBurst {
			now := time.Now()
			drainedAt.CompareAndSwap(nil, &now)
		}
		received.Add(size)
	})
	queuedBefore := routeQueued(t, rig.a)
	began := time.Now()
	rig.burst(t)
	forcedStop("rm163", "A and B, once A had queued the burst,", 40*time.Second, rig.a.proc.Cmd.Process.Pid, rig.b.proc.Cmd.Process.Pid)
	if queued := routeQueued(t, rig.a) - queuedBefore; queued < routeBurst {
		t.Fatalf("A queued %d of the burst's %d bytes for its route to B: the burst never entered the route", queued, routeBurst)
	}
	var d drain
	var after []string
	testwait.Until(t, "the burst to drain, a server to log the route closed as stale, or both servers to log a route closed", func() (string, bool) {
		closed := rig.readCloses(time.Now())
		crossed, drained := received.Load(), drainedAt.Load()
		if (crossed < routeBurst || drained == nil) && !stale(closed) && (len(rig.closedA.closes) == 0 || len(rig.closedB.closes) == 0) {
			return fmt.Sprintf("%d of the burst's %d bytes across; routes closed since it began: %d", crossed, routeBurst, len(closed)), false
		}
		d.crossed, d.took = crossed, time.Since(began)
		for _, c := range closed {
			if drained == nil || c.seen.Before(*drained) {
				d.closed = append(d.closed, c.reason)
			} else {
				after = append(after, c.reason)
			}
		}
		return "", true
	})
	t.Logf("burst outcome after %s: %d of %d bytes across; closes before drain: %v; closes after drain: %v",
		d.took, d.crossed, routeBurst, d.closed, after)
	return d
}

// idleRouteCloses sends the burst where no subscriber listens, so none of it enters the route from
// A to B on natsConf (startRouteRig), holds the idle route for routeStaleBound from the burst's
// start, and returns the route closes both servers logged since the burst began.
func idleRouteCloses(t *testing.T, r *clusteredHubRender, binary, natsConf string) []routeClose {
	t.Helper()
	rig := startRouteRig(t, r, binary, natsConf, nil)
	began := time.Now()
	rig.burst(t)
	testwait.Span(t, time.Until(began.Add(routeStaleBound)),
		"a close the route's ping has not made yet is in no state the test reads: the row proves its absence over the pinned ping's own floor")
	return rig.readCloses(time.Now())
}

// routeQueued counts cumulative route payload, including routes that have since closed. A read of
// /varz that fails is tried again until the shared wait's bound.
func routeQueued(t *testing.T, s *hubServer) int64 {
	t.Helper()
	return testwait.Until(t, s.name+"'s /varz to answer", func() (int64, bool) {
		var varz struct {
			OutBytes       int64 `json:"out_bytes"`
			OutClientBytes int64 `json:"out_client_bytes"`
		}
		if err := s.monitorJSON("/varz", &varz); err != nil {
			return 0, false
		}
		return varz.OutBytes - varz.OutClientBytes, true
	})
}

// drainedFirst is nil when the burst drained before any server closed the route, and otherwise
// says which close came first.
func drainedFirst(d drain) error {
	switch {
	case slices.Contains(d.closed, staleReason):
		return fmt.Errorf("the route was closed as stale before the burst drained, with %d of its %d bytes across", d.crossed, routeBurst)
	case len(d.closed) > 0:
		return fmt.Errorf("the route was closed (%s) before the burst drained, with %d of its %d bytes across", strings.Join(d.closed, ", "), d.crossed, routeBurst)
	}
	return nil
}

// The chart's pin keeps a busy route open until its full burst drains. Without the pin, A's
// shortened top-level ping closes the route as stale before the burst drains. A burst no
// subscriber takes never enters the route, and the pinned route it leaves idle is not closed as
// stale within routeStaleBound.
func TestClusteredNatsHubRoutesKeepTheirPingBesideACallout(t *testing.T) {
	// Not parallel: the pinned route races its production 60 s ping floor against a wall-clock proxy rate.
	forcedStart(t, "rm163")
	keys := newLiveHubKeys(t)
	args := withoutTailnet(liveHubArgs(keys))
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	r := renderClusteredHubArgs(t, keys, args)
	compact := strings.Join(strings.Fields(r.natsConf), "")
	require.Contains(t, compact, `"no_advertise":true,"ping_interval":"30s","ping_max":2,"port":6222,`,
		"the rendered cluster block pins the routes' ping:\n%s", r.natsConf)
	require.True(t, strings.HasSuffix(r.authConf, calloutPingLines), "auth.conf ends with the callout's ping lines:\n%s", r.authConf)
	require.Len(t, routePinEntry.FindAllString(r.natsConf, -1), 2, "the pin's two entries:\n%s", r.natsConf)
	withoutPin := routePinEntry.ReplaceAllString(r.natsConf, "")
	require.NotContains(t, withoutPin, "ping_")
	natsServer := installTools(t, t.TempDir(), natsServerTool)[0]

	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, drainedFirst(drainARoute(t, r, natsServer, r.natsConf)))
	})
	t.Run("control: without the pin", func(t *testing.T) {
		t.Parallel()
		require.ErrorContains(t, drainedFirst(drainARoute(t, r, natsServer, withoutPin)),
			"closed as stale before the burst drained", "without the pin the burst drained with no route closed as stale")
	})
	t.Run("control: a burst that never crosses", func(t *testing.T) {
		t.Parallel()
		require.False(t, stale(idleRouteCloses(t, r, natsServer, r.natsConf)),
			"an idle route was closed as stale within %s of the burst", routeStaleBound)
	})
}
