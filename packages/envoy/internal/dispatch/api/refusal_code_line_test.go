package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// lineCode is the one code field of an access-log line, and whether the line holds one.
var lineCode = regexp.MustCompile(` code=(\S+)(?: |$)`)

// A refusal's access-log line names the wire name its body carries, after the four timings: the
// v1 name on a /api/v1 request and the v2 name on a /api/v2 request, the name a keyed write's
// handler refused with and the name a kept replay of that refusal stores, in both versions,
// ANSWER_NOT_KEPT on the 2xx it keeps the status of, the name of the last answer where a drain's
// 413 replaces a refusal, a status change's refusal, INTERNAL for an as-of read the writer refuses
// at its cut, and the name a peer's failed test hook answers. A success names none, and nor does a
// read of several records answered 200 some of whose members their single reads refused.
func TestAnAPIRefusalsLineNamesTheWireCode(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	rule := newRuleRig(t, true)
	handler := rule.handler
	parent := rule.file(t, "A parent the status change refuses", "in_progress", "")
	keyed := newKeyedRigWith(t, testServerOptions{}, "/api/v1/refusal/{thing}/writes",
		func(_ int32, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", keyedAnswerKept+1))
		})
	keyedHandler := accesslog.Handler("/api/v1/refusal/{thing}/writes", keyed.handler)
	logged := captureLog(t)

	// answered serves one request and returns its response with the one access-log line it wrote.
	answered := func(t *testing.T, serve func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, string) {
		t.Helper()
		before := len(accessLines(t, logged))
		response := serve()
		lines := accessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("the request wrote %d access-log lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
		}
		return response, lines[0]
	}
	// namesCode requires the answer to be status, its body to carry code, and its line to name
	// that code once, after the four timings.
	namesCode := func(t *testing.T, response *httptest.ResponseRecorder, line string, status int, code string) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("the answer is %d %s, want %d", response.Code, response.Body.String(), status)
		}
		if bodyCode, _ := refusalOf(t, response); bodyCode != code {
			t.Fatalf("the body names %q, want %q: %s", bodyCode, code, response.Body.String())
		}
		if !strings.Contains(line, " status="+strconv.Itoa(status)+" ") {
			t.Errorf("access-log line %q does not name status %d", line, status)
		}
		if found := lineCode.FindAllStringSubmatch(line, -1); len(found) != 1 || found[0][1] != code {
			t.Errorf("access-log line %q does not name code %q once", line, code)
		}
		// Timings fails the test where the line does not carry its four timings in one run, so
		// the field it ends on, roster_wait_ms, is there for the order check.
		accesslogtest.Timings(t, line)
		if strings.Index(line, " code=") < strings.Index(line, " roster_wait_ms=") {
			t.Errorf("access-log line %q does not hold its code after the timings", line)
		}
	}

	t.Run("the v1 name on a v1 request and the v2 name on a v2 request", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, "alice")
		})
		namesCode(t, response, line, http.StatusNotFound, "NOT_FOUND")
		response, line = answered(t, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1", nil, "alice")
		})
		namesCode(t, response, line, http.StatusNotFound, "ISSUE_NOT_FOUND")
	})

	t.Run("a success names no code", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent, nil, "alice")
		})
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/issues/%s = %d %s", parent, response.Code, response.Body.String())
		}
		if strings.Contains(line, " code=") {
			t.Fatalf("access-log line %q names a code on a success", line)
		}
	})

	t.Run("a keyed write's refusal and its replay name the code the key kept", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			send := func() *httptest.ResponseRecorder {
				return keyedRequest(t, handler, http.MethodPost, "/api/"+version+"/issues", map[string]any{"project": ruleProject}, "alice", "line-kept-refusal-"+version)
			}
			first, firstLine := answered(t, send)
			namesCode(t, first, firstLine, http.StatusBadRequest, "INVALID_ISSUE")
			again, againLine := answered(t, send)
			if !replayed(again) || again.Body.String() != first.Body.String() {
				t.Fatalf("%s: the repeat was not the first refusal's replay: %d %s", version, again.Code, again.Body.String())
			}
			namesCode(t, again, againLine, http.StatusBadRequest, "INVALID_ISSUE")
		}
	})

	t.Run("a read of several records answered 200 names no code its members were refused with", func(t *testing.T) {
		reads := []string{
			"/api/v1/issues/NOPE-1/summary",
			"/api/v1/issues/" + parent,
			"/api/v1/issues/" + parent + "/summary",
		}
		for _, version := range []string{"v1", "v2"} {
			response, line := answered(t, func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, referenceReadsOf(version, reads...), nil, "alice")
			})
			if response.Code != http.StatusOK {
				t.Fatalf("%s: the read of several records answered %d %s", version, response.Code, response.Body.String())
			}
			members := decodeBody[page[referenceRead]](t, response).Items
			if len(members) != len(reads) || members[0].Status != http.StatusNotFound || members[1].Status != http.StatusBadRequest || members[2].Status != http.StatusOK {
				t.Fatalf("%s: the members are %+v, want a 404, a 400 INVALID_QUERY and a 200", version, members)
			}
			if !strings.Contains(line, " status=200 ") || strings.Contains(line, " code=") {
				t.Errorf("%s: access-log line %q names a member's code on the request's 200", version, line)
			}
		}
	})

	t.Run("ANSWER_NOT_KEPT names itself on the 2xx status it keeps", func(t *testing.T) {
		send := func() *httptest.ResponseRecorder {
			return keyedRequest(t, keyedHandler, http.MethodPost, "/api/v1/refusal/a/writes", nil, "alice", "line-large-answer")
		}
		first, firstLine := answered(t, send)
		if first.Code != http.StatusCreated || strings.Contains(firstLine, " code=") {
			t.Fatalf("the first answer is %d on line %q, want 201 with no code", first.Code, firstLine)
		}
		again, againLine := answered(t, send)
		if !replayed(again) {
			t.Fatalf("the repeat was not a replay: %d %s", again.Code, again.Body.String())
		}
		namesCode(t, again, againLine, http.StatusCreated, "ANSWER_NOT_KEPT")
	})

	t.Run("a drain's 413 over a refusal names the last answer", func(t *testing.T) {
		drain := func(size int64) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/NOPE-1/messages", endlessBody(size))
				request.Header.Set("X-Dispatch-User", "alice")
				request.Header.Set(contracts.DispatchLoginHeader, "bob")
				request.Header.Set("Content-Type", "application/json")
				return serveRefusalRequest(handler, request)
			}
		}
		small, smallLine := answered(t, drain(512))
		if small.Code != http.StatusConflict {
			t.Fatalf("the small body was answered %d %s, want the inner 409", small.Code, small.Body.String())
		}
		inner, _ := refusalOf(t, small)
		namesCode(t, small, smallLine, http.StatusConflict, inner)
		large, largeLine := answered(t, drain(maxJSONRequestBytes+1))
		namesCode(t, large, largeLine, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
		if inner == "REQUEST_TOO_LARGE" {
			t.Fatalf("the inner refusal is the drain's own code %q, so the last note is not told from it", inner)
		}
	})

	t.Run("a status change's refusal names its code", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return rule.send(t, statusChangeOf(parent, map[string]any{}))
		})
		namesCode(t, response, line, http.StatusBadRequest, "STATUS_CHANGE_INPUT")
	})

	t.Run("an as-of read refused at its cut names INTERNAL with the base's bytes", func(t *testing.T) {
		data, err := os.ReadFile("testdata/refusal-bytes.json")
		if err != nil {
			t.Fatal(err)
		}
		var golden apiRefusalRows
		if err := json.Unmarshal(data, &golden); err != nil {
			t.Fatal(err)
		}
		internal := golden["v2/infra979/delivery-settings-get"]
		const route = "GET /api/v1/issues/{key}"
		cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
		refused := accesslog.HandlerFunc("/api/v1/issues/{key}", func(w http.ResponseWriter, r *http.Request) {
			accesslog.NoteCut(r.Context(), accesslog.CutFromAsOf)
			// The misnamed member is the refusal's cause, which a server logs and a test panics on.
			answer := &pastAnswer{ResponseWriter: w, route: route, cut: cut, misnamed: func(string, error) {}}
			answer.serve(r, func(w http.ResponseWriter, r *http.Request) {
				leaveOut(r.Context(), "/route_status", "/title")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "the present answer")
			})
		})
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return serveRefusalRequest(refused, httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil))
		})
		namesCode(t, response, line, http.StatusInternalServerError, "INTERNAL")
		if response.Body.String() != internal.Body {
			t.Errorf("the refused answer is %q, want the base's INTERNAL bytes %q", response.Body.String(), internal.Body)
		}
		if !strings.Contains(line, " cut=as_of") {
			t.Errorf("access-log line %q does not name its cut", line)
		}
	})

	t.Run("a test hook whose peer answers a failure names the code the peer rendered", func(t *testing.T) {
		hooks, database, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: clocktest.New(refusalFixtureTime)})
		deps.Clock = clocktest.New(refusalFixtureTime)
		fanout := &server{deps: deps}
		served.testHooks = &testHookFanout{server: fanout, waiting: make(map[string]*testHookWait)}
		// A fan-out whose pool is closed cannot reach its peers: it answers 503 for them.
		closed := storetest.SecondProcess(t, database)
		closed.Pool.Close()
		fanout.deps.Store = closed
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return dispatchRequest(t, hooks, http.MethodPost, "/api/v2/_test/live/disconnect", nil, "alice")
		})
		namesCode(t, response, line, http.StatusServiceUnavailable, "TEST_HOOK_UNAVAILABLE")
	})
}
