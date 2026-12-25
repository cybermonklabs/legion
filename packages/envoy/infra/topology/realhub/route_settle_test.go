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

// The hub's settle check reads each member's /routez and /varz as nats-server serves them, and
// counts a peer as routed only over its whole pool of connections, the larger of the two members'
// pool sizes: the system account's pinned connection ("account": "$SYS") stays up while every pool
// connection between two members is down, and the pool's next registration, the first again,
// clears each one's record of the other. Two members that solicited each other at once can each
// hold one pool connection that the other is closing; only the whole pool shows a connection both
// hold, so a pool of 1 is refused. Every connection a member lists, pooled or pinned, must also
// report a measured round trip ("rtt"): one that its dialer lists after the other member closed it
// as a duplicate never gets the PONG that measures it. Each row serves three members' /routez, and
// its pool size on /varz, from stand-in monitors through the hub's own reader.
func TestTheHubsSettleCheckCountsOnlyAPoolConnectionAsARouteToAPeer(t *testing.T) {
	t.Parallel()
	route := func(rid int, peer, account string) map[string]any {
		r := map[string]any{"rid": rid, "remote_name": peer, "rtt": "1.2ms"}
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
	// unmeasured is a connection as a member lists it before its first PONG.
	unmeasured := func(rid int, peer, account string) map[string]any {
		r := route(rid, peer, account)
		r["rtt"] = "0s"
		return r
	}
	// crossed is a connection as its dialer lists it after the other member closed it as a
	// duplicate: it never gets the PONG that measures it.
	crossed := func(rid int, peer, account string) map[string]any {
		r := unmeasured(rid, peer, account)
		r["did_solicit"] = true
		return r
	}
	for _, row := range []struct {
		name    string
		pool    int
		members func() map[string][]map[string]any
		want    string
	}{
		{"a full pool between every two members", 3, full, ""},
		{"a pair crossed in pool slot 0: n1 and n2 each list only the slot-0 connection it dialed, which the other closed", 3, func() map[string][]map[string]any {
			members := full()
			members["n1"] = append([]map[string]any{route(8, "n2", "$SYS"), crossed(31, "n2", "")}, pool("n3", 19, 16, 17, 18)...)
			members["n2"] = append([]map[string]any{route(8, "n1", "$SYS"), crossed(29, "n1", "")}, pool("n3", 19, 16, 17, 18)...)
			return members
		}, "member n1 holds 1 of the 3 pool connections to member n2"},
		{"a pair crossed in pool slot 2: n1 and n2 each list the whole pool, slot 2 the connection it dialed, which the other closed", 3, func() map[string][]map[string]any {
			members := full()
			members["n1"] = append([]map[string]any{route(8, "n2", "$SYS"), route(31, "n2", ""), route(32, "n2", ""), crossed(34, "n2", "")}, pool("n3", 19, 16, 17, 18)...)
			members["n2"] = append([]map[string]any{route(8, "n1", "$SYS"), route(29, "n1", ""), route(30, "n1", ""), crossed(35, "n1", "")}, pool("n3", 19, 16, 17, 18)...)
			return members
		}, `member n1's route 34 to member n2 reports no measured round trip (rtt "0s")`},
		{"a pair crossed on the route pinned to the system account: n1 and n2 each list the $SYS connection it dialed, which the other closed", 3, func() map[string][]map[string]any {
			members := full()
			members["n1"] = append([]map[string]any{crossed(8, "n2", "$SYS"), route(31, "n2", ""), route(32, "n2", ""), route(33, "n2", "")}, pool("n3", 19, 16, 17, 18)...)
			members["n2"] = append([]map[string]any{crossed(12, "n1", "$SYS"), route(29, "n1", ""), route(30, "n1", ""), route(31, "n1", "")}, pool("n3", 19, 16, 17, 18)...)
			return members
		}, `member n1's route 8 to member n2, pinned to account $SYS, reports no measured round trip (rtt "0s")`},
		{"a whole pool whose last connection n2 accepted has had no PONG yet", 3, func() map[string][]map[string]any {
			members := full()
			members["n2"] = append([]map[string]any{route(8, "n1", "$SYS"), route(29, "n1", ""), route(30, "n1", ""), unmeasured(31, "n1", "")}, pool("n3", 19, 16, 17, 18)...)
			return members
		}, `member n2's route 31 to member n1 reports no measured round trip (rtt "0s")`},
		{"two members that reach each other only over the system connection, each with a full pool to the third", 3, func() map[string][]map[string]any {
			members := full()
			members["n1"] = append(pool("n2", 8), pool("n3", 19, 16, 17, 18)...)
			members["n2"] = append(pool("n1", 8), pool("n3", 19, 16, 17, 18)...)
			return members
		}, "member n1 has no pool route to member n2"},
		{"a route pool of 1, whose one connection each member may hold alone", 1, func() map[string][]map[string]any {
			return map[string][]map[string]any{
				"n1": append(pool("n2", 8, 31), pool("n3", 19, 16)...),
				"n2": append(pool("n1", 8, 29), pool("n3", 19, 16)...),
				"n3": append(pool("n1", 11, 8), pool("n2", 15, 12)...),
			}
		}, "member n1 and member n2 run a route pool of 1, which cannot show a connection both hold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, err := standInSettle(t, row.pool, row.members)
			switch {
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Fatalf("the settle check answered %q, %v; want a refusal naming %q", set, err, row.want)
			case row.want == "" && err != nil:
				t.Fatalf("the settle check refused: %v", err)
			}
		})
	}
}

func standInSettle(t *testing.T, poolSize int, members func() map[string][]map[string]any) (string, error) {
	t.Helper()
	h := &hub{http: &http.Client{Transport: &http.Transport{}}, ctx: testwait.Context(t)}
	t.Cleanup(h.http.CloseIdleConnections)
	for _, name := range []string{"n1", "n2", "n3"} {
		monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var answer any
			switch r.URL.Path {
			case "/routez":
				answer = map[string]any{"routes": members()[name]}
			case "/varz":
				answer = map[string]any{"cluster": map[string]any{"pool_size": poolSize}}
			default:
				http.NotFound(w, r)
				return
			}
			body, err := json.Marshal(answer)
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
