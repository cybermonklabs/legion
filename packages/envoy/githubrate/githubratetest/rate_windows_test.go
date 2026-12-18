package githubratetest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A stand-in of one installation's REST counters answers each window apart, as GitHub does
// (INFRA-3663's rate-counters report, §2.2, §2.3): a call routed to X raises only X's used count;
// at X's limit X refuses with GitHub's primary refusal, naming X's reset, while a call routed to Y
// is still answered from Y's count; once X's reset passes, X starts again with the call counted
// and a reset an hour later. A request its route names no window of gets no rate header and
// counts nowhere.
func TestRateWindowsAnswerEachWindowApart(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 28, 0, 0, time.UTC)
	var mu sync.Mutex
	now := start
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	x, y := start.Add(2*time.Minute), start.Add(48*time.Minute)
	windows := NewRateWindows(func(r *http.Request) string {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/workflows"):
			return "X"
		case strings.HasSuffix(r.URL.Path, "/commits"):
			return "Y"
		}
		return ""
	}, clock, map[string]RateWindow{"X": {Used: 4998, Limit: 5000, Reset: x}, "Y": {Used: 14, Limit: 5000, Reset: y}})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if windows.Answer(w, r) {
			return
		}
		_, _ = io.WriteString(w, "[]")
	}))
	t.Cleanup(server.Close)
	get := func(path string) *http.Response {
		t.Helper()
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		response.Body = io.NopCloser(strings.NewReader(string(body)))
		return response
	}
	want := func(what string, response *http.Response, status int, used, remaining int, reset time.Time) {
		t.Helper()
		header := response.Header
		if response.StatusCode != status || header.Get("X-RateLimit-Resource") != "core" ||
			header.Get("X-RateLimit-Used") != strconv.Itoa(used) || header.Get("X-RateLimit-Remaining") != strconv.Itoa(remaining) ||
			header.Get("X-RateLimit-Limit") != "5000" || header.Get("X-RateLimit-Reset") != strconv.FormatInt(reset.Unix(), 10) {
			t.Fatalf("%s: status %d, headers %v; want %d, core, used %d, remaining %d, limit 5000, reset %s",
				what, response.StatusCode, header, status, used, remaining, reset.Format(time.TimeOnly))
		}
	}
	const workflows, commits = "/repos/acme/web/actions/workflows", "/repos/acme/web/commits"

	want("X's first call", get(workflows), http.StatusOK, 4999, 1, x)
	want("Y's first call, apart from X's", get(commits), http.StatusOK, 15, 4985, y)
	want("X's last call", get(workflows), http.StatusOK, 5000, 0, x)
	refused := get(workflows)
	want("X at its limit", refused, http.StatusForbidden, 5000, 0, x)
	if body, _ := io.ReadAll(refused.Body); !strings.Contains(string(body), "API rate limit exceeded for installation") {
		t.Fatalf("X's refusal says %q, want GitHub's primary refusal", body)
	}
	want("Y while X refuses", get(commits), http.StatusOK, 16, 4984, y)
	if calls, refusals := windows.Calls("X"), windows.Refusals("X"); calls != 2 || refusals != 1 {
		t.Fatalf("X counted %d calls and %d refusals, want 2 and 1", calls, refusals)
	}
	if calls, refusals := windows.Calls("Y"), windows.Refusals("Y"); calls != 2 || refusals != 0 {
		t.Fatalf("Y counted %d calls and %d refusals, want 2 and 0", calls, refusals)
	}

	other := get("/repos/acme/web")
	if other.StatusCode != http.StatusOK || other.Header.Get("X-RateLimit-Resource") != "" || other.Header.Get("X-RateLimit-Used") != "" {
		t.Fatalf("a request routed to no window: status %d, headers %v; want 200 and no rate header", other.StatusCode, other.Header)
	}
	if windows.Calls("X")+windows.Calls("Y") != 4 {
		t.Fatalf("a request routed to no window counted in a window")
	}

	mu.Lock()
	now = x.Add(time.Second)
	mu.Unlock()
	want("X after its reset", get(workflows), http.StatusOK, 1, 4999, x.Add(time.Second).Add(time.Hour))

	windows.Set("Y", RateWindow{Used: 5000, Limit: 5000, Reset: y})
	want("Y set at its limit", get(commits), http.StatusForbidden, 5000, 0, y)
	if refusals := windows.Refusals("Y"); refusals != 1 {
		t.Fatalf("Y counted %d refusals after Set at its limit, want 1", refusals)
	}
}
