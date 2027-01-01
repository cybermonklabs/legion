package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

func lateWriter(t *testing.T, late func(s *stub)) *stub {
	t.Helper()
	s := newStub(t, `create table versions (n int); create table settlements_pending (id int)`)
	s.mux.HandleFunc("GET /read", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	s.settling = func(context.Context) { late(s) }
	return s
}

// The run settles no read, so what the last one started is written after its answer: it is compared as what
// came after the last request, and in no request's place. The work it leaves owed is named there too, and a
// difference names its world, which no request gives it.
func TestWhatIsWrittenAfterTheLastRequestIsCompared(t *testing.T) {
	t.Parallel()
	read := sidebyside.Request{World: "reads", Mount: "GET /read", Method: http.MethodGet, Target: "/read", Answer: &sidebyside.Answer{Status: http.StatusNoContent}}
	writes := func(n int) *stub {
		var once sync.Once
		return lateWriter(t, func(s *stub) {
			once.Do(func() {
				s.exec(t, `with owed as (insert into settlements_pending values (1)) insert into versions values ($1)`, n)
			})
		})
	}
	noneFound(t, sendTo(t, writes(1), writes(1), read, read))
	log := sendTo(t, writes(1), writes(2), read, read)
	if len(log.Differences) != 1 || log.Differences[0].Request != 2 || !strings.HasPrefix(log.Differences[0].Where, "table versions") {
		t.Fatalf("differences %+v, want the late row's alone, after the two requests", log.Differences)
	}
	if world := log.Differences[0].World; world != "reads" {
		t.Errorf("the late row's difference names the world %q, want reads", world)
	}
	found := newReport(nil, nil, log, scope{})
	if exit, why := found.verdict(); exit != 1 || found.Differences[0].Route != afterLast {
		t.Errorf("exit %d (%s) with the difference at %q, want 1 and %q", exit, why, found.Differences[0].Route, afterLast)
	}
	if want := []notCovered{{What: afterLast, Why: "leaves work owed in settlements_pending after the settle"}}; !slices.Equal(found.Background, want) {
		t.Errorf("background work: %+v, want %+v", found.Background, want)
	}
}

func TestASideThatNeverSettlesAfterTheLastRequestIsADifference(t *testing.T) {
	t.Parallel()
	read := sidebyside.Request{World: "reads", Mount: "GET /read", Method: http.MethodGet, Target: "/read", Answer: &sidebyside.Answer{Status: http.StatusNoContent}}
	log := sendTo(t, lateWriter(t, func(*stub) {}), lateWriter(t, func(s *stub) { s.exec(t, `insert into versions values (1)`) }), read)
	namedOnly(t, log.Differences, "settle")
	for _, found := range log.Differences {
		if found.World != "reads" {
			t.Errorf("the difference at %q names the world %q, want reads", found.Where, found.World)
		}
	}
	whole := newReport(nil, nil, joinRuns([]worldRun{{name: "reads", log: log}, {name: "hooks", log: newRunLog(nil)}}).log, scope{})
	if exit, why := whole.verdict(); exit != 1 || !strings.Contains(why, "1 worlds stopped") {
		t.Errorf("exit %d (%s), want 1 and the world named", exit, why)
	}
	if summary := whole.markdown(); !strings.Contains(summary, "After its last request, the head of the world reads never settled.") {
		t.Errorf("the report does not say where the world stopped:\n%s", summary)
	}
}

// A server that reads no offset answers the same page for ever.
func TestAListWhosePagesRepeatIsReadNoFurtherAndNamed(t *testing.T) {
	t.Parallel()
	repeating := func() *stub {
		s := newStub(t, "")
		s.mux.HandleFunc("GET /api/v2/me/marks", func(w http.ResponseWriter, r *http.Request) {
			limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
			if err != nil {
				limit = 2
			}
			var items []map[string]string
			for k := range limit {
				items = append(items, map[string]string{"kind": "ask", "id": fmt.Sprintf("%06d", k)})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		})
		return s
	}
	log := sendTo(t, repeating(), repeating(), sidebyside.Request{Mount: "GET /api/v2/me/marks", Method: http.MethodGet, Target: "/api/v2/me/marks"})
	namedOnly(t, log.Differences, "body /items (the whole list)")
	if !strings.Contains(log.Differences[0].Head, "its page at 200 repeats an item") {
		t.Errorf("the head's list ends with %q, want the page that repeats named", log.Differences[0].Head)
	}
}

// A server can answer 101 to an upgrade that no client accepts, so the status alone does not show an open socket.
func TestASocketThatTheClientRefusesIsADifference(t *testing.T) {
	t.Parallel()
	serving := func(accepted bool) *stub {
		s := newStub(t, "")
		s.mux.HandleFunc("GET /ws/live", func(w http.ResponseWriter, r *http.Request) {
			if accepted {
				conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: none\r\n\r\n"))
			_ = conn.Close()
		})
		return s
	}
	open := sidebyside.Request{Mount: "GET /ws/live", Method: http.MethodGet, Target: "/ws/live", Socket: true, Answer: &sidebyside.Answer{Status: http.StatusSwitchingProtocols}}
	noneFound(t, sendTo(t, serving(true), serving(true), open))
	log := sendTo(t, serving(true), serving(false), open)
	if !slices.ContainsFunc(log.Differences, func(found comparison.Difference) bool {
		return found.Where == "the opening of the socket" && found.Base == "opened" && strings.HasPrefix(found.Head, "refused by the client")
	}) {
		t.Errorf("differences %+v, want the opening that the client refused on the head", log.Differences)
	}
}

func TestAClientProgramIsGivenThePasswordInItsEnvironmentAlone(t *testing.T) {
	t.Parallel()
	for address, want := range map[string][2]string{
		"postgres://runner:s%23cret@db:5432/side?sslmode=disable": {"postgres://runner@db:5432/side?sslmode=disable", "PGPASSWORD=s#cret"},
		"postgres://runner@db/side?password=secret":               {"postgres://runner@db/side", "PGPASSWORD=secret"},
		"postgres://runner@/side?host=/run/postgres":              {"postgres://runner@/side?host=/run/postgres", ""},
	} {
		got, env, err := withoutPassword(address)
		if err != nil || got != want[0] || strings.Join(env, " ") != want[1] {
			t.Errorf("%s: the program is given %q and %q (%v), want %q", address, got, env, err, want)
		}
	}
	const broken = "postgres://runner:secret@db:port/side"
	if _, _, err := withoutPassword(broken); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("an address that does not parse: %v, want an error that does not hold the password", err)
	}
}
