//go:build natslive

package realhub_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The hub's settle check reads each member's /routez as nats-server serves it, and counts a peer
// as routed only over a pool connection: the system account's pinned connection ("account":
// "$SYS") stays up while every pool connection between two members is down, and the pool's next
// registration, the first again, clears each one's record of the other. Each row serves three
// members' /routez from stand-in monitors through the hub's own reader. A fresh route has no
// round-trip measurement until the peer answers its PING.
func TestTheHubsSettleCheckCountsOnlyAPoolConnectionAsARouteToAPeer(t *testing.T) {
	t.Parallel()
	route := func(rid int, peer, account string, started time.Time) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer, "start": started.UTC().Format(time.RFC3339Nano), "rtt": "1ms"}
		if account != "" {
			r["account"] = account
		}
		return r
	}
	pool := func(peer string, started time.Time, pinned int, rids ...int) []map[string]any {
		routes := []map[string]any{route(pinned, peer, "$SYS", started)}
		for _, rid := range rids {
			routes = append(routes, route(rid, peer, "", started))
		}
		return routes
	}
	full := func(old time.Time) map[string][]map[string]any {
		return map[string][]map[string]any{
			"n1": append(pool("n2", old, 8, 31, 32, 33), pool("n3", old, 19, 16, 17, 18)...),
			"n2": append(pool("n1", old, 8, 29, 30, 31), pool("n3", old, 19, 16, 17, 18)...),
			"n3": append(pool("n1", old, 11, 8, 9, 10), pool("n2", old, 15, 12, 13, 14)...),
		}
	}
	for _, row := range []struct {
		name     string
		members  func(now time.Time) map[string][]map[string]any
		want     string
		poolSize int
	}{
		{"a full pool between every two members", func(now time.Time) map[string][]map[string]any {
			return full(now.Add(-3 * time.Second))
		}, "", initialRoutePoolSize},
		{"one pool connection between every two members", func(now time.Time) map[string][]map[string]any {
			old := now.Add(-3 * time.Second)
			members := full(old)
			members["n1"] = append(pool("n2", old, 8, 31), pool("n3", old, 19, 16)...)
			members["n2"] = append(pool("n1", old, 8, 29), pool("n3", old, 19, 16)...)
			members["n3"] = append(pool("n1", old, 11, 8), pool("n2", old, 15, 12)...)
			return members
		}, "", 1},
		{"two members that reach each other only over the system connection, each with a full pool to the third", func(now time.Time) map[string][]map[string]any {
			old := now.Add(-3 * time.Second)
			members := full(old)
			members["n1"] = append(pool("n2", old, 8), pool("n3", old, 19, 16, 17, 18)...)
			members["n2"] = append(pool("n1", old, 8), pool("n3", old, 19, 16, 17, 18)...)
			return members
		}, "member n1 has 0 pooled routes and 1 system routes to n2", initialRoutePoolSize},
		{"a full pool with one connection younger than the settle time", func(now time.Time) map[string][]map[string]any {
			members := full(now.Add(-3 * time.Second))
			members["n3"][1] = route(8, "n1", "", now.Add(time.Hour))
			members["n3"][1]["rtt"] = "0s"
			return members
		}, "member n3's route 8 to n1 has not measured a round trip", initialRoutePoolSize},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, err := standInSettle(t, row.members, row.poolSize)
			switch {
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("the settle check answered %q, %v; want a refusal naming %q", set, err, row.want)
			case row.want == "" && err != nil:
				t.Fatalf("the settle check refused: %v", err)
			}
		})
	}
}

func standInSettle(t *testing.T, members func(now time.Time) map[string][]map[string]any, poolSize int) (string, error) {
	t.Helper()
	h := &hub{http: &http.Client{Transport: &http.Transport{}}, ctx: testwait.Context(t)}
	t.Cleanup(h.http.CloseIdleConnections)
	for _, name := range []string{"n1", "n2", "n3"} {
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/routez" {
				http.NotFound(w, r)
				return
			}
			body, err := json.Marshal(map[string]any{"routes": members(time.Now())[name]})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(monitor.Close)
		h.monitors = append(h.monitors, monitor.URL)
		h.poolSizes = append(h.poolSizes, poolSize)
	}
	return h.settledRoutes()
}
