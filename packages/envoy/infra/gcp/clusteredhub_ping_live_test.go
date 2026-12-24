//go:build natslive

package gcp_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	routeBurst        = 12 << 20
	routeRate         = 400_000
	routeStaleBound   = 7 * time.Second
	routeCrossedFloor = routeRate * int64(routeStaleBound/time.Second) / 2
)

var staleRoute = regexp.MustCompile(`(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{6}) \[INF\] .*Router connection closed: Stale Connection`)

var routePinEntry = regexp.MustCompile(`"ping_(interval|max)":\s*("30s"|2),?\s*`)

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

type drained struct {
	burst, queued, stale, crossedAt time.Time
	crossed                         int64
}

func (d drained) closedBy(from time.Time, bound time.Duration) bool {
	return !d.stale.IsZero() && !d.stale.After(from.Add(bound))
}

func (d drained) log(t *testing.T) {
	t.Helper()
	if d.stale.IsZero() {
		t.Logf("no route was closed as stale within %s of the burst (queued in %s); %d of %d bytes had crossed %s after the burst began",
			time.Since(d.burst).Round(time.Second), d.queued.Sub(d.burst).Round(time.Millisecond), d.crossed, routeBurst, d.crossedAt.Sub(d.burst).Round(time.Millisecond))
	} else {
		t.Logf("a route was closed as stale %s after the burst began and %s after A had queued it; %d of %d bytes had crossed %s after the burst began",
			d.stale.Sub(d.burst).Round(time.Millisecond), d.stale.Sub(d.queued).Round(time.Millisecond), d.crossed, routeBurst, d.crossedAt.Sub(d.burst).Round(time.Millisecond))
	}
}

// routeWait is what drainARoute waits for once A has queued the burst.
type routeWait int

const (
	untilBound routeWait = iota
	untilFloorThenBound
	untilStaleClose
)

func drainARoute(t *testing.T, r *clusteredHubRender, binary, natsConf, subject string, until routeWait) drained {
	t.Helper()
	host := testport.LoopbackIP().String()
	b := startHubServers(t, "B", host, 1, func(ports []int) []*hubServer {
		b := r.newHubServer(t, r.release+"-1", binary, natsConf, host, ports)
		b.peers = []*hubServer{b}
		return []*hubServer{b}
	})[0]
	proxy := testnats.StartProxy(t, "nats://"+net.JoinHostPort(b.host, strconv.Itoa(b.route)), testnats.ProxyRate(routeRate))
	a := startHubServers(t, "A", host, 1, func(ports []int) []*hubServer {
		a := r.newHubServer(t, r.release+"-0", binary, natsConf, host, ports)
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

	sub, err := testnats.ConnectSeed(t, b.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(sub.Close)
	var received atomic.Int64
	var probed atomic.Bool
	_, err = sub.Subscribe("load.probe", func(*natsgo.Msg) { probed.Store(true) })
	require.NoError(t, err)
	_, err = sub.Subscribe(subject, func(m *natsgo.Msg) { received.Add(int64(len(m.Data))) })
	require.NoError(t, err)
	require.NoError(t, sub.Flush())
	pub, err := testnats.ConnectSeed(t, a.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	within(t, "B's subscription reaches A", func() error {
		require.NoError(t, pub.Publish("load.probe", nil))
		require.NoError(t, pub.Flush())
		if !probed.Load() {
			return errors.New("no probe through yet")
		}
		return nil
	})

	payload := make([]byte, 16<<10)
	var d drained
	d.burst = time.Now()
	for range routeBurst / len(payload) {
		require.NoError(t, pub.Publish("load.burst", payload))
	}
	require.NoError(t, pub.FlushTimeout(30*time.Second))
	d.queued = time.Now()
	staleClose := func() (time.Time, bool) {
		return firstStaleRoute(t, a.proc.Output.String(), b.proc.Output.String())
	}
	switch until {
	case untilStaleClose:
		d.stale = testwait.Until(t, "A or B to log a route it closed as stale", staleClose)
		d.crossed, d.crossedAt = received.Load(), time.Now()
		d.log(t)
		return d
	case untilFloorThenBound:
		d.crossed = testwait.Until(t, fmt.Sprintf("%d bytes of the burst at B's subscriber", routeCrossedFloor), func() (int64, bool) {
			n := received.Load()
			return n, n >= routeCrossedFloor
		})
		d.crossedAt = time.Now()
	}
	// No event shows that a route stayed open through the stale bound, only the bound passing with
	// no close logged, so this waits for the time itself; the second past the bound lets a close
	// logged by then reach the servers' output.
	time.Sleep(time.Until(d.queued.Add(routeStaleBound + time.Second)))
	if until == untilBound {
		d.crossed, d.crossedAt = received.Load(), time.Now()
	}
	d.stale, _ = staleClose()
	d.log(t)
	return d
}

func pinnedRouteKept(d drained) error {
	if d.closedBy(d.burst, routeStaleBound) {
		return fmt.Errorf("the route was closed as stale %s after the burst began despite its longer interval",
			d.stale.Sub(d.burst))
	}
	return nil
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubRoutesKeepTheirPingBesideACallout(t *testing.T) {
	keys := newLiveHubKeys(t)
	args := withoutTailnet(liveHubArgs(keys))
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	r := renderClusteredHubArgs(t, keys, args)
	dir := t.TempDir()
	config := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(config, []byte(r.natsConf), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, clusteredHubAuthConfKey), []byte(r.authConf), 0o600))
	t.Setenv("SERVER_NAME", r.release+"-0")
	opts, err := natsserver.ProcessConfigFile(config)
	require.NoError(t, err)
	require.NotNil(t, opts.AuthCallout)
	require.Equal(t, 20*time.Second, opts.PingInterval)
	require.Equal(t, 2, opts.MaxPingsOut)
	require.Equal(t, 30*time.Second, opts.Cluster.PingInterval)
	require.Equal(t, 2, opts.Cluster.MaxPingsOut)

	require.Len(t, routePinEntry.FindAllString(r.natsConf, -1), 2)
	withoutPin := routePinEntry.ReplaceAllString(r.natsConf, "")
	fastPin := routePinEntry.ReplaceAllStringFunc(r.natsConf, func(entry string) string {
		return strings.Replace(entry, `"30s"`, `"4s"`, 1)
	})
	fast := *r
	const clientInterval = "ping_interval: \"20s\""
	require.Contains(t, r.authConf, clientInterval)
	fast.authConf = strings.Replace(r.authConf, clientInterval, "ping_interval: \"2s\"", 1)
	natsServer := hubFixturePath(t, natsServerTool)
	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, pinnedRouteKept(drainARoute(t, &fast, natsServer, fastPin, "load.burst", untilFloorThenBound)))
	})
	t.Run("control: without the pin", func(t *testing.T) {
		t.Parallel()
		d := drainARoute(t, &fast, natsServer, withoutPin, "load.burst", untilStaleClose)
		require.True(t, d.closedBy(d.queued, routeStaleBound),
			"without the pin the route was not closed as stale within %s of A queuing the burst", routeStaleBound)
	})
	t.Run("control: a burst that never crosses", func(t *testing.T) {
		t.Parallel()
		d := drainARoute(t, &fast, natsServer, fastPin, "load.elsewhere", untilBound)
		require.False(t, d.closedBy(d.burst, routeStaleBound), "an idle route was closed as stale")
	})
}
