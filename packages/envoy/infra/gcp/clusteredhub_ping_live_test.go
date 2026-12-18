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
	// The independent idle-route observation keeps its original production-ping window.
	routeStaleBound = 60 * time.Second
)

// Only A's fixture auth.conf uses these lines. An hour-long write deadline prevents a stalled
// proxy from closing the route for lack of writes instead of exercising the ping under test.
const routePingLines = "ping_interval: \"1s\"\nping_max: 5\nwrite_deadline: \"1h\"\n"

// routeClosed is nats-server's line for a route it closed, with the reason and the peer's server
// name. From nats-server 2.15.3 the line ends with ", Host: <host>" after the name.
var routeClosed = regexp.MustCompile(`(?m)\[INF\] .* - rid:\d+ - Router connection closed: (.+) - Remote: ([^,\s]+)(?:, Host: \S+)?$`)

const staleReason = "Stale Connection"

func closeReasons(out, remote string) []string {
	var reasons []string
	for _, m := range routeClosed.FindAllStringSubmatch(out, -1) {
		if m[2] == remote {
			reasons = append(reasons, m[1])
		}
	}
	return reasons
}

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

func stale(closes []routeClose) bool {
	return slices.ContainsFunc(closes, func(c routeClose) bool { return c.reason == staleReason })
}

// staleRoute matches nats-server's line for a route it closed as stale, with its local timestamp
// (server/client.go:2128-2130; logger.go's flags hold microseconds).
var staleRoute = regexp.MustCompile(`(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{6}) \[INF\] .*Router connection closed: Stale Connection`)

// routePinEntry matches one entry of the routes' ping pin in the rendered nats.conf's cluster block.
var routePinEntry = regexp.MustCompile(`"ping_(interval|max)":\s*("30s"|2),?\s*`)

// firstStaleRoute is the earliest time either output logs a route closed as stale, and whether one
// did.
func firstStaleRoute(t *testing.T, outputs ...string) (time.Time, bool) {
	t.Helper()
	var first time.Time
	for _, out := range outputs {
		for _, m := range staleRoute.FindAllStringSubmatch(out, -1) {
			at, err := time.ParseInLocation("2006/01/02 15:04:05.000000", m[1], time.Local)
			require.NoError(t, err)
			if first.IsZero() || at.Before(first) {
				first = at
			}
		}
	}
	return first, !first.IsZero()
}

// fate records whether the burst entered the route, its byte count and any close observed before
// it drained. took is diagnostic. The burst/queued/stale timestamps retain the independent idle
// route observation's original window and assertion.
type fate struct {
	burst, queued, stale time.Time
	crossed              int64
	entered              bool
	closed               []string
	took                 time.Duration
}

// closedBy reports whether a server closed the route as stale no later than d after from.
func (d fate) closedBy(from time.Time, bound time.Duration) bool {
	return !d.stale.IsZero() && !d.stale.After(from.Add(bound))
}

// drainARoute runs the rendered route configuration between A and B through a rate-limited
// proxy. Busy routes end on a drain or a close, not an elapsed verdict bound. A burst with no
// subscriber retains the original idle-route observation instead.
func drainARoute(t *testing.T, r *clusteredHubRender, binary, natsConf, subject string) fate {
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
	var received atomic.Int64
	var drainedAt atomic.Pointer[time.Time]
	var probed atomic.Bool
	_, err = sub.Subscribe("load.probe", func(*natsgo.Msg) { probed.Store(true) })
	require.NoError(t, err)
	_, err = sub.Subscribe(subject, func(m *natsgo.Msg) {
		size := int64(len(m.Data))
		if received.Load()+size >= routeBurst {
			now := time.Now()
			drainedAt.CompareAndSwap(nil, &now)
		}
		received.Add(size)
	})
	require.NoError(t, err)
	require.NoError(t, sub.FlushWithContext(ctx))
	pub, err := testnats.AwaitConnectSeed(t, a.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	within(t, "B's subscription reaches A", func() error {
		require.NoError(t, pub.Publish("load.probe", nil))
		require.NoError(t, pub.FlushWithContext(ctx))
		if !probed.Load() {
			return errors.New("no probe through yet")
		}
		return nil
	})

	closedA := closeLog{before: len(closeReasons(a.proc.Output.String(), b.name))}
	closedB := closeLog{before: len(closeReasons(b.proc.Output.String(), a.name))}
	queuedBefore := routeQueued(t, a)
	payload := make([]byte, 16<<10)
	var d fate
	d.burst = time.Now()
	for range routeBurst / len(payload) {
		require.NoError(t, pub.Publish("load.burst", payload))
	}
	// Once the flush returns, A has read every message and queued all route payload it will send.
	require.NoError(t, pub.FlushWithContext(ctx))
	d.queued = time.Now()
	if queued := routeQueued(t, a) - queuedBefore; queued < routeBurst {
		t.Logf("A queued %d of the burst's %d bytes for its routes; observing the idle route", queued, routeBurst)
		time.Sleep(time.Until(d.burst.Add(routeStaleBound)))
		d.crossed = received.Load()
		time.Sleep(time.Until(d.queued.Add(routeStaleBound + time.Second)))
		d.stale, _ = firstStaleRoute(t, a.proc.Output.String(), b.proc.Output.String())
		d.took = time.Since(d.burst)
		return d
	}
	d.entered = true
	var after []string
	testwait.Until(t, "the burst to drain, a server to log the route closed as stale, or both servers to log a route closed", func() (string, bool) {
		now := time.Now()
		closedA.read(a.proc.Output.String(), b.name, now)
		closedB.read(b.proc.Output.String(), a.name, now)
		crossed, drained := received.Load(), drainedAt.Load()
		closed := slices.Concat(closedA.closes, closedB.closes)
		if (crossed < routeBurst || drained == nil) && !stale(closed) && (len(closedA.closes) == 0 || len(closedB.closes) == 0) {
			return fmt.Sprintf("%d of the burst's %d bytes across; routes closed since it began: %d", crossed, routeBurst, len(closed)), false
		}
		d.crossed, d.took = crossed, time.Since(d.burst)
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

// routeQueued counts cumulative route payload, including routes that have since closed.
// Short monitoring reads are polling attempts, never a fatal direct snapshot.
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

func drainedFirst(d fate) error {
	switch {
	case !d.entered:
		return errors.New("the burst never entered the route, so none of it drained across")
	case slices.Contains(d.closed, staleReason):
		return fmt.Errorf("the route was closed as stale before the burst drained, with %d of its %d bytes across", d.crossed, routeBurst)
	case len(d.closed) > 0:
		return fmt.Errorf("the route was closed (%s) before the burst drained, with %d of its %d bytes across", strings.Join(d.closed, ", "), d.crossed, routeBurst)
	}
	return nil
}

// The chart's pin keeps a busy route open until its full burst drains. Without the pin, A's
// shortened top-level ping closes the route as stale before the burst drains. The no-subscriber
// case separately checks that an idle route is not closed as stale in its original window.
func TestClusteredNatsHubRoutesKeepTheirPingBesideACallout(t *testing.T) {
	// Not parallel: the pinned route races its production 60 s ping floor against a wall-clock proxy rate.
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
		require.NoError(t, drainedFirst(drainARoute(t, r, natsServer, r.natsConf, "load.burst")))
	})
	t.Run("control: without the pin", func(t *testing.T) {
		t.Parallel()
		require.ErrorContains(t, drainedFirst(drainARoute(t, r, natsServer, withoutPin, "load.burst")),
			"closed as stale before the burst drained", "without the pin the burst drained with no route closed as stale")
	})
	t.Run("control: a burst that never crosses", func(t *testing.T) {
		t.Parallel()
		d := drainARoute(t, r, natsServer, r.natsConf, "load.elsewhere")
		require.False(t, d.closedBy(d.burst, routeStaleBound), "an idle route was closed as stale")
	})
}
