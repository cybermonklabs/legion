//go:build natslive

package gcp_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	routeBurst = 4 << 20
	routeFlood = 32 << 20
	routeRate  = 400_000
)

const (
	routePingMax = 3
	staleRoute   = "Router connection closed: Stale Connection"
)

var routePingLines = "ping_interval: \"1s\"\nping_max: " + strconv.Itoa(routePingMax) + "\n"

var routePingTimer = regexp.MustCompile(`(rid:\d+) - Router Ping Timer`)

var routePinEntry = regexp.MustCompile(`"ping_(interval|max)":\s*("30s"|2),?\s*`)

type routedPair struct {
	a, b     *hubServer
	aRoute   uint64
	bRoute   uint64
	pub      *natsgo.Conn
	received atomic.Int64
}

func (p *routedPair) closedStale() bool {
	closed := func(s *hubServer, rid uint64) bool {
		return s.count(fmt.Sprintf(" - rid:%d - %s", rid, staleRoute)) > 0
	}
	return closed(p.a, p.aRoute) || closed(p.b, p.bRoute)
}

func (s *hubServer) routeOf(subject string) (uint64, error) {
	var routez struct {
		Routes []struct {
			Rid  uint64   `json:"rid"`
			Subs []string `json:"subscriptions_list"`
		} `json:"routes"`
	}
	if err := getJSON("http://"+net.JoinHostPort(s.host, strconv.Itoa(s.monitor))+"/routez?subs=1", &routez); err != nil {
		return 0, err
	}
	for _, route := range routez.Routes {
		if slices.Contains(route.Subs, subject) {
			return route.Rid, nil
		}
	}
	return 0, fmt.Errorf("no route of %s carries %s yet", s.name, subject)
}

func routeAToB(t *testing.T, sender, r *clusteredHubRender, binary, natsConf string) *routedPair {
	t.Helper()
	host := testport.LoopbackIP().String()
	b := startHubServers(t, "B", host, 1, func(ports []int) []*hubServer {
		b := r.newHubServer(t, r.release+"-1", binary, natsConf, host, ports)
		b.peers = []*hubServer{b}
		return []*hubServer{b}
	})[0]
	proxy := testnats.StartProxy(t, "nats://"+net.JoinHostPort(b.host, strconv.Itoa(b.route)), testnats.ProxyRate(routeRate))
	a := startHubServers(t, "A", host, 1, func(ports []int) []*hubServer {
		a := sender.newHubServer(t, r.release+"-0", binary, natsConf, host, ports)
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
	pair := &routedPair{a: a, b: b}
	var probed atomic.Bool
	_, err = sub.Subscribe("load.burst", func(m *natsgo.Msg) { pair.received.Add(int64(len(m.Data))) })
	require.NoError(t, err)
	_, err = sub.Subscribe("load.probe", func(*natsgo.Msg) { probed.Store(true) })
	require.NoError(t, err)
	require.NoError(t, sub.FlushWithContext(testnats.Context(t)))
	pub, err := testnats.ConnectSeed(t, a.url(), r.keys.operatorSeed)
	require.NoError(t, err)
	t.Cleanup(pub.Close)
	within(t, "B's subscription reaches A", func() error {
		require.NoError(t, pub.Publish("load.probe", nil))
		require.NoError(t, pub.FlushWithContext(testnats.Context(t)))
		if !probed.Load() {
			return errors.New("no probe through yet")
		}
		return nil
	})
	_, err = pub.Subscribe("load.back", func(*natsgo.Msg) {})
	require.NoError(t, err)
	require.NoError(t, pub.FlushWithContext(testnats.Context(t)))
	within(t, "both servers name the route between the two clients", func() (err error) {
		if pair.aRoute, err = a.routeOf("load.burst"); err != nil {
			return err
		}
		pair.bRoute, err = b.routeOf("load.back")
		return err
	})
	pair.pub = pub
	return pair
}

func (p *routedPair) publish(t *testing.T, subject string, burst int) {
	t.Helper()
	payload := make([]byte, 16<<10)
	for range burst / len(payload) {
		require.NoError(t, p.pub.Publish(subject, payload))
	}
	require.NoError(t, p.pub.FlushWithContext(testnats.Context(t)))
}

func (p *routedPair) drained(t *testing.T, burst int64) bool {
	t.Helper()
	began := time.Now()
	p.publish(t, "load.burst", int(burst))
	crossed := testwait.Until(t, "the burst to cross the route, or a server to close its route as stale", func() (int64, bool) {
		crossed := p.received.Load()
		return crossed, crossed == burst || p.closedStale()
	})
	t.Logf("%d of the burst's %d bytes had crossed %s after it began", crossed, burst, time.Since(began).Round(time.Millisecond))
	return crossed == burst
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
	require.Contains(t, r.authConf, calloutPingLines)
	sender := *r
	sender.authConf = strings.Replace(r.authConf, calloutPingLines, routePingLines, 1)
	natsServer := hubFixturePath(t, natsServerTool)
	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		pair := routeAToB(t, &sender, r, natsServer, r.natsConf)
		require.True(t, pair.drained(t, routeBurst), "the pinned route was closed as stale before the burst had crossed it")
	})
	t.Run("control: without the pin", func(t *testing.T) {
		t.Parallel()
		pair := routeAToB(t, &sender, r, natsServer, withoutPin)
		require.False(t, pair.drained(t, routeFlood), "without the pin the burst crossed the route before a server closed it as stale")
	})
	t.Run("control: a burst that never crosses", func(t *testing.T) {
		t.Parallel()
		pair := routeAToB(t, &sender, r, natsServer, withoutPin)
		pair.publish(t, "load.elsewhere", routeBurst)
		published := len(pair.a.proc.Output.String())
		testwait.Until(t, fmt.Sprintf("%d ping timers of one idle route on A, which closes a route at timer %d when no ping is answered", routePingMax+2, routePingMax+1), func() (map[string]int, bool) {
			timers := map[string]int{}
			for _, timer := range routePingTimer.FindAllStringSubmatch(pair.a.proc.Output.String()[published:], -1) {
				timers[timer[1]]++
				if timers[timer[1]] == routePingMax+2 {
					return timers, true
				}
			}
			return timers, false
		})
	})
}
