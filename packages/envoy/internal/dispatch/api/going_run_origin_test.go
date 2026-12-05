package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

// The origin of a command-bar run's searches (going_runs' client, caller_kind and caller_id, the
// migration 20261201094101): POST /api/v1/going/runs keeps the caller and the client of its
// request on the run's row, and each search the run's tools make in process, as the run's person
// and with no User-Agent, is recorded as the answerer's for them (routeCall).

// startGoingRunAs starts a run of words through POST /api/v1/going/runs on handler, as request
// sends it, with agent as its User-Agent, and answers the run's id.
func startGoingRunAs(t *testing.T, handler http.Handler, request *http.Request, agent string) string {
	t.Helper()
	request.Header.Set("User-Agent", agent)
	response := serveSearch(handler, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/going/runs with %q answered %d %s", agent, response.Code, response.Body.String())
	}
	return decodeBody[goingRun](t, response).ID
}

// goingRunOrigin is what the run's row stores of the request that started it: its client and its
// caller's kind and id, "null" for a column that holds none.
func goingRunOrigin(t *testing.T, rig goingRunsRig, run string) (client, kind, id string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(client, 'null'), coalesce(caller_kind, 'null'), coalesce(caller_id, 'null') from going_runs where id = $1::uuid
	`, run).Scan(&client, &kind, &id); err != nil {
		t.Fatalf("read the origin the run %s stores: %v", run, err)
	}
	return client, kind, id
}

// A run started through POST /api/v1/going/runs keeps on its row the client and the caller of its
// request, as the request's access-log line names them and an answer run's searches record them
// (searchorigin.ForAnswerRun): a person at the browser, with the browser's User-Agent, is stored
// as the user they are; the person's own personal token, sent by the dispatch command, as that
// token; a User-Agent of 300 bytes, a three-byte character across byte 256, is stored cut as the
// line cuts it (accesslog.Clip); and a User-Agent that is not UTF-8, Latin-1's é (0xE9), which a
// text column refuses, is stored as a search's record keeps it, U+FFFD in the byte's place.
func TestAGoingRunStoresTheClientAndCallerOfItsRequest(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	personal := personalTokenHolding(t, rig.database, model.ScopePerson)
	const browser = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	long := strings.Repeat("a", 255) + "€" + strings.Repeat("b", 42)
	person := func(t *testing.T) *http.Request {
		return newDispatchRequest(t, http.MethodPost, "/api/v1/going/runs", map[string]any{"words": "what moved on DEMO-12?"}, "alice")
	}
	for _, row := range []struct {
		name, agent string
		send        func(*testing.T) *http.Request
		kind        string
		stored      string
	}{
		{"a person at the browser", browser, person, accesslog.KindUser, browser},
		{"a personal token", "dispatch/1.4.0 (example-plugin)", func(t *testing.T) *http.Request {
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/going/runs", map[string]any{"words": "close DEMO-12"}, "")
			request.Header.Set("Authorization", "Bearer "+personal)
			return request
		}, accesslog.KindToken, "dispatch/1.4.0 (example-plugin)"},
		{"a User-Agent past the line's bound", long, person, accesslog.KindUser, accesslog.Clip(long)},
		{"a User-Agent that is not UTF-8", "dispatch/1.4.0 (caf\xe9)", person, accesslog.KindUser, "dispatch/1.4.0 (caf\uFFFD)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := startGoingRunAs(t, rig.handler, row.send(t), row.agent)
			client, kind, id := goingRunOrigin(t, rig, run)
			if client != row.stored || kind != row.kind || id != "alice" {
				t.Errorf("the run's row stores the client %q and the caller %s %q; want %q and %s %q",
					client, kind, id, row.stored, row.kind, "alice")
			}
		})
	}
}

// A run's dispatch_search call reaches the search route in process, as the run's person and with
// no User-Agent, and its search is the answerer's all the same: one record, source answerer, with
// the client and the caller of the request that started the run, which routeCall reads off the
// run's row (searchorigin.WithAnswerer). A run whose row an earlier build wrote, which stores no
// client and no caller, records its search as the answerer's too, for no client and the anonymous
// caller, as the access log names a request nothing was noted on.
func TestTheDispatchSearchToolsSearchRecordsItsRunsClient(t *testing.T) {
	t.Parallel()
	rig := newGoingAgentRig(t, nil)
	rig.served.deps.Identity = headerIdentity(rig.database)
	// search makes run's dispatch_search call of words under token, and answers the one record
	// its search stored.
	search := func(t *testing.T, run, token, words string) storedSearchRecord {
		t.Helper()
		answer, err := rig.call(goingRouteCall(run, token, 1, 1, "dispatch_search", map[string]any{"query": words}))
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("dispatch_search of %q answered %d %s, %v; want 200", words, answer.Status, answer.Body, err)
		}
		rig.served.detached.wait()
		return oneSearchRecord(t, rig.database, "words = $1", words)
	}

	t.Run("a run started through POST /api/v1/going/runs", func(t *testing.T) {
		const agent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
		run := startGoingRunAs(t, rig.mux, newDispatchRequest(t, http.MethodPost, "/api/v1/going/runs", map[string]any{"words": "where is the quernstone?"}, "alice"), agent)
		claimed := rig.claim(t, "i-search-origin")
		if claimed == nil || claimed.ID != run {
			t.Fatalf("the claim took %+v, want the run %s", claimed, run)
		}
		record := search(t, run, claimed.LeaseToken, "quernstone")
		if record.Source != searchorigin.AnswererSource || record.CallerKind != accesslog.KindUser || record.CallerID != "alice" || record.Client != agent {
			t.Errorf("the tool's search is recorded as %s for %s %q from %q, want answerer for user %q from %q",
				record.Source, record.CallerKind, record.CallerID, record.Client, "alice", agent)
		}
	})

	t.Run("a run whose row stores no client", func(t *testing.T) {
		run, token := rig.working(t, "alice", "where is the millstone?")
		record := search(t, run, token, "millstone")
		if record.Source != searchorigin.AnswererSource || record.CallerKind != accesslog.KindAnonymous || record.CallerID != "" || record.Client != "" {
			t.Errorf("the tool's search is recorded as %s for %s %q from %q, want answerer for %s with no id and no client",
				record.Source, record.CallerKind, record.CallerID, record.Client, accesslog.KindAnonymous)
		}
	})
}
