//go:build testhooks

package main

import (
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// serverTimes holds the times that a server tells, by each address at which a rig dials it.
var serverTimes sync.Map

// expiryURL is the address of the test's server for all of its expiry rigs, and for the proxies before them. A relay
// directly before the server moves the times that it tells, so both connections of a listener hear the same ones.
func expiryURL(t *testing.T) string {
	t.Helper()
	return timedURL(t, testnats.URL(t))
}

func timedURL(t *testing.T, url string) string {
	t.Helper()
	if timed, known := timedServers.Load(url); known {
		return timed.(string)
	}
	times := &randomTime{}
	server := testnats.StartUnansweredRelayOn(t, url, "expiry.unused")
	server.ShiftTimes(times.at)
	timedServers.Store(url, server.URL())
	serverTimes.Store(server.URL(), times)
	t.Cleanup(func() {
		timedServers.Delete(url)
		serverTimes.Delete(server.URL())
	})
	return server.URL()
}

var timedServers sync.Map

// before is the address of a proxy before the server at url, for a rig that dials the proxy alone.
func before(t *testing.T, url, proxy string) string {
	t.Helper()
	times, known := serverTimes.Load(url)
	if !known {
		t.Fatalf("the server at %s tells no times of its own", url)
	}
	serverTimes.Store(proxy, times)
	t.Cleanup(func() { serverTimes.Delete(proxy) })
	return proxy
}

// reach moves the time on to now, or leaves it where it is past now already.
func (c *randomTime) reach(now time.Time) {
	from := time.Now().Round(0)
	ahead := now.Round(0).Sub(from)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.leaps) == 0 && ahead <= 0 || len(c.leaps) > 0 && ahead <= c.leaps[len(c.leaps)-1].ahead {
		return
	}
	c.leaps = append(c.leaps, randomLeap{from: from, ahead: ahead})
}
