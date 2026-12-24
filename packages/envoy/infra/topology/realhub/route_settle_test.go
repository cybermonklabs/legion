//go:build natslive

package realhub_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The hub's settle check reads each member's /routez as nats-server serves it, and counts a peer
// as routed only over a pool connection: the system account's pinned connection ("account":
// "$SYS") stays up while every pool connection between two members is down, and the pool's next
// registration, the first again, clears each one's record of the other. Each row serves three
// members' /routez from stand-in monitors through the hub's own reader.
func TestTheHubsSettleCheckCountsOnlyAPoolConnectionAsARouteToAPeer(t *testing.T) {
	t.Parallel()
	route := func(rid int, peer, account string) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer}
		if account != "" {
			r["account"] = account
		}
		return r
	}
	pool := func(peer string, pinned int, rids ...int) []map[string]any {
		routes := []map[string]any{route(pinned, peer, "$SYS")}
		for _, rid := range rids {
			routes = append(routes, route(rid, peer, ""))
		}
		return routes
	}
	full := func() map[string][]map[string]any {
		return map[string][]map[string]any{
			"n1": append(pool("n2", 8, 31, 32, 33), pool("n3", 19, 16, 17, 18)...),
			"n2": append(pool("n1", 8, 29, 30, 31), pool("n3", 19, 16, 17, 18)...),
			"n3": append(pool("n1", 11, 8, 9, 10), pool("n2", 15, 12, 13, 14)...),
		}
	}
	for _, row := range []struct {
		name    string
		members func() map[string][]map[string]any
		want    string
	}{
		{"a full pool between every two members", full, ""},
		{"one pool connection between every two members", func() map[string][]map[string]any {
			members := full()
			members["n1"] = append(pool("n2", 8, 31), pool("n3", 19, 16)...)
			members["n2"] = append(pool("n1", 8, 29), pool("n3", 19, 16)...)
			return members
		}, ""},
		{"two members that reach each other only over the system connection, each with a full pool to the third", func() map[string][]map[string]any {
			members := full()
			members["n1"] = append(pool("n2", 8), pool("n3", 19, 16, 17, 18)...)
			members["n2"] = append(pool("n1", 8), pool("n3", 19, 16, 17, 18)...)
			return members
		}, "member n1 has no pool route to member n2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, err := standInSettle(t, row.members)
			switch {
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("the settle check answered %q, %v; want a refusal naming %q", set, err, row.want)
			case row.want == "" && err != nil:
				t.Fatalf("the settle check refused: %v", err)
			}
		})
	}
}

func standInSettle(t *testing.T, members func() map[string][]map[string]any) (string, error) {
	t.Helper()
	h := &hub{http: &http.Client{Transport: &http.Transport{}}, ctx: testwait.Context(t)}
	t.Cleanup(h.http.CloseIdleConnections)
	for _, name := range []string{"n1", "n2", "n3"} {
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/routez" {
				http.NotFound(w, r)
				return
			}
			body, err := json.Marshal(map[string]any{"routes": members()[name]})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(monitor.Close)
		h.monitors = append(h.monitors, monitor.URL)
	}
	return h.settledRoutes()
}
