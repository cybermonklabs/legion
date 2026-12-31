//go:build ratewindowlong

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	windowX = "X"
	windowY = "Y"

	twoWindowLimit        = 5000
	twoWindowTokenPrefix  = "ghs_windows_"
	twoWindowInstallation = "77"
)

const (
	windowXResetsAfter = 240 * time.Second
	windowYResetsAfter = windowXResetsAfter + 5*time.Minute + 30*time.Second
)

const windowRefusedMsg = "dispatch githubapp: GitHub refused a call on one rate window; calls whose last answer named that window wait for the recorded hold to end"

const lastMinuteLate = 30 * time.Second

type twoWindowGitHub struct {
	server  *httptest.Server
	windows *githubratetest.RateWindows

	yReset, graphQLReset time.Time

	mu         sync.Mutex
	minted     int
	tokenReads []string
}

func startTwoWindowGitHub(t *testing.T, xReset, yReset time.Time) *twoWindowGitHub {
	t.Helper()
	g := &twoWindowGitHub{yReset: yReset, graphQLReset: xReset.Add(time.Hour)}
	g.windows = githubratetest.NewRateWindows(twoWindowRoute, nil, map[string]githubratetest.RateWindow{
		windowX: {Used: 0, Limit: twoWindowLimit, Reset: xReset},
		windowY: {Used: 100, Limit: twoWindowLimit, Reset: yReset},
	})
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

func twoWindowRoute(r *http.Request) string {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+twoWindowTokenPrefix) {
		return ""
	}
	switch path := r.URL.Path; {
	case strings.HasPrefix(path, "/repos/acme/web/issues/"), path == "/repos/acme/web/actions/workflows":
		return windowX
	case strings.HasPrefix(path, "/repos/acme/web/pulls/"), path == "/installation/repositories":
		return windowY
	}
	return ""
}

func (g *twoWindowGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+twoWindowTokenPrefix) {
		g.serveApp(w, r)
		return
	}
	g.mu.Lock()
	g.tokenReads = append(g.tokenReads, r.Method+" "+r.URL.Path)
	g.mu.Unlock()
	if g.windows.Answer(w, r) {
		return
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/installation/repositories":
		_, _ = fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/web"}]}`)
	case r.Method == http.MethodGet && path == "/repos/acme/web/actions/workflows":
		_, _ = fmt.Fprint(w, `{"total_count":0,"workflows":[]}`)
	case r.Method == http.MethodGet && path == "/rate_limit":
		_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{
			"core":    g.rateLimitCore(),
			"graphql": map[string]any{"limit": twoWindowLimit, "used": 0, "remaining": twoWindowLimit, "reset": g.graphQLReset.Unix()},
		}})
	case r.Method == http.MethodGet && (strings.HasPrefix(path, "/repos/acme/web/pulls/") || strings.HasPrefix(path, "/repos/acme/web/issues/")):
		number := path[strings.LastIndex(path, "/")+1:]
		_, _ = fmt.Fprintf(w, `{"number":%s,"state":"open","title":"Ship it"}`, number)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

func (g *twoWindowGitHub) rateLimitCore() map[string]any {
	return map[string]any{"limit": twoWindowLimit, "used": 100, "remaining": twoWindowLimit - 100, "reset": g.yReset.Unix()}
}

func (g *twoWindowGitHub) serveApp(w http.ResponseWriter, r *http.Request) {
	installation := map[string]any{"id": 77, "app_slug": "multiprocess", "account": map[string]any{"login": "acme"}, "permissions": map[string]string{
		"contents": "read", "actions": "read", "pull_requests": "read", "checks": "read", "metadata": "read", "statuses": "read",
	}}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/web/installation":
		_ = json.NewEncoder(w).Encode(installation)
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		listed := []any{}
		if r.URL.Query().Get("page") == "1" {
			listed = append(listed, installation)
		}
		_ = json.NewEncoder(w).Encode(listed)
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
		g.mu.Lock()
		g.minted++
		token := twoWindowTokenPrefix + strconv.Itoa(g.minted)
		g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		_, _ = fmt.Fprint(w, `{"id":4242,"slug":"multiprocess"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		_, _ = fmt.Fprint(w, `[]`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

func (g *twoWindowGitHub) proxiedReads() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var reads []string
	for _, read := range g.tokenReads {
		if strings.HasPrefix(read, "GET /repos/acme/web/issues/") || strings.HasPrefix(read, "GET /repos/acme/web/pulls/") {
			reads = append(reads, read)
		}
	}
	return reads
}

func windowScope(reset time.Time) string {
	return "installation:" + twoWindowInstallation + "/core/" + strconv.FormatInt(reset.Unix(), 10)
}

type readingWindow struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset time.Time      `json:"reset"`
	Own   map[string]int `json:"own"`
}

func readingWindows(t *testing.T, line dispatchlog.Line, field string) ([]readingWindow, bool) {
	t.Helper()
	raw, present := line.Attrs[field]
	if !present {
		return nil, false
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode %s %v: %v", field, raw, err)
	}
	var windows []readingWindow
	if err := json.Unmarshal(encoded, &windows); err != nil {
		t.Fatalf("decode %s %s: %v", field, encoded, err)
	}
	return windows, true
}

func windowResetAt(windows []readingWindow, reset time.Time) (readingWindow, bool) {
	for _, window := range windows {
		if window.Reset.Sub(reset).Abs() <= 2*time.Second {
			return window, true
		}
	}
	return readingWindow{}, false
}

func lastMinuteLine(t *testing.T, p *dispatchProcess, who string, reset time.Time) dispatchlog.Line {
	t.Helper()
	what := fmt.Sprintf("%s's before_reset line of installation 77 in the last minute before %s", who, reset.UTC().Format(time.RFC3339))
	return testwait.Until(t, what, func() (dispatchlog.Line, bool) {
		for _, line := range p.linesMatching(logLine(githubrate.Msg)) {
			at, err := parseLineTime(line)
			if err == nil && line.Attrs["installation_id"] == twoWindowInstallation && line.Attrs["before_reset"] == true &&
				!at.Before(reset.Add(-githubrate.LastMinute)) && at.Before(reset) {
				return line, true
			}
		}
		if time.Now().After(reset.Add(lastMinuteLate)) {
			t.Fatalf("%s wrote no before_reset line of installation 77 in the last minute before %s:\n%s",
				who, reset.UTC().Format(time.RFC3339), p.Output.String())
		}
		return dispatchlog.Line{}, false
	})
}

type proxyAnswer struct {
	status           int
	retryAfter, code string
	sent             time.Time
}

func readProxyThrough(t *testing.T, p *dispatchProcess, item string) proxyAnswer {
	t.Helper()
	sent := time.Now()
	status, retryAfter, code := p.proxyRead(t, "/api/github/rest/repos/acme/web/"+item)
	return proxyAnswer{status: status, retryAfter: retryAfter, code: code, sent: sent}
}

func requireRead(t *testing.T, step string, answer proxyAnswer) {
	t.Helper()
	if answer.status != http.StatusOK {
		t.Fatalf("%s: status %d code %q, want 200", step, answer.status, answer.code)
	}
}

func requireLimited(t *testing.T, step string, answer proxyAnswer, reset time.Time) {
	t.Helper()
	if answer.status != http.StatusServiceUnavailable || answer.code != "GITHUB_RATE_LIMITED" {
		t.Fatalf("%s: status %d code %q, want 503 GITHUB_RATE_LIMITED", step, answer.status, answer.code)
	}
	left := int(math.Ceil(reset.Sub(answer.sent).Seconds()))
	if seconds, err := strconv.Atoi(answer.retryAfter); err != nil || seconds < 1 || seconds > left+1 {
		t.Errorf("%s: Retry-After %q, want at least 1 and at most the %d s left to its window's reset", step, answer.retryAfter, left)
	}
}

// GitHub keeps several REST counters of one installation at once, each with its own window and the
// full limit, the endpoint choosing which one charges a call, so a refusal on one window leaves the
// others' calls to be answered. Two real processes over one Postgres and NATS read acme/web through
// their GitHub proxies from a GitHub that keeps two windows of installation 77: X, at its limit, for
// the issue reads, and Y for the pull request reads. A refused call holds, in either process, only
// the routes whose last answer named the refusing window, the other window's routes are still sent,
// a second refusal holds its window too, and the hold ends at the window's own reset. Each
// process's reading line names every live window with its own calls, and the reading writes a
// last-minute line for each window.
func TestTwoProcessesHoldOnlyTheRefusedWindowAndNameEveryWindow(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	cmdtest.Build(t, "envoy-dispatch", serverTag)
	pair := newPair(t)
	start := time.Now().Truncate(time.Second)
	xReset, yReset := start.Add(windowXResetsAfter), start.Add(windowYResetsAfter)
	github := startTwoWindowGitHub(t, xReset, yReset)
	env := githubAppEnv(t, github.server.URL)
	env["DISPATCH_TEST_RATE_READING_BEFORE_RESET"] = "60s"
	pair.start(t, env)

	for _, process := range []struct {
		who string
		p   *dispatchProcess
	}{{"A", pair.a}, {"B", pair.b}} {
		first := serverReading(t, process.p, process.who+"'s first reading of installation 77", func(line dispatchlog.Line) bool {
			return line.Attrs["installation_id"] == twoWindowInstallation
		})
		if first.Attrs["error"] != nil {
			t.Fatalf("%s's first reading failed: %v", process.who, first)
		}
		windows, present := readingWindows(t, first, "core_windows")
		_, namesX := windowResetAt(windows, xReset)
		_, namesY := windowResetAt(windows, yReset)
		if !present || len(windows) != 2 || !namesX || !namesY {
			t.Errorf("%s's first line has core_windows %v (present %t), want X (reset %s, its workflows read) and Y (reset %s, its repository listing): %v",
				process.who, windows, present, xReset.UTC().Format(time.RFC3339), yReset.UTC().Format(time.RFC3339), first)
		}
		if first.Attrs["core_reset"] != xReset.UTC().Format(time.RFC3339) {
			t.Errorf("%s's first line has core_reset %v, want X's %s, the window its own workflows read named: %v",
				process.who, first.Attrs["core_reset"], xReset.UTC().Format(time.RFC3339), first)
		}
	}
	github.windows.Set(windowX, githubratetest.RateWindow{Used: twoWindowLimit, Limit: twoWindowLimit, Reset: xReset})

	refusals := func(step, window string, want int) {
		t.Helper()
		if got := github.windows.Refusals(window); got != want {
			t.Fatalf("%s: the stand-in refused %d calls on %s, want %d (X's last minute begins %s; now %s); GitHub was sent %v",
				step, got, window, want, xReset.Add(-githubrate.LastMinute).UTC().Format(time.RFC3339),
				time.Now().UTC().Format(time.RFC3339), github.proxiedReads())
		}
	}
	heldRows := func(step string, want ...string) {
		t.Helper()
		rows, err := pair.database.Pool.Query(context.Background(), `
			select scope from github_rate_limits
			where until > now() and (scope = $1 or starts_with(scope, $1 || '/'))
			order by until, scope`, "installation:"+twoWindowInstallation)
		if err != nil {
			t.Fatalf("%s: read the shared ledger: %v", step, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: the shared ledger holds %v (%v) of installation %s, want %v", step, got, err, twoWindowInstallation, want)
		}
	}

	requireRead(t, "step 1: A reads pulls/1 (Y)", readProxyThrough(t, pair.a, "pulls/1"))
	requireLimited(t, "step 1: A reads issues/1, which X refuses", readProxyThrough(t, pair.a, "issues/1"), xReset)
	refusals("step 1", windowX, 1)
	heldRows("step 1", windowScope(xReset))

	requireLimited(t, "step 2: A reads issues/2, held by X's refusal", readProxyThrough(t, pair.a, "issues/2"), xReset)
	refusals("step 2", windowX, 1)
	if answer := readProxyThrough(t, pair.a, "pulls/3"); answer.status != http.StatusOK {
		t.Fatalf("step 2: A reads pulls/3 (Y, which GitHub has not refused): status %d code %q Retry-After %q, want 200: the installation is held, not X's routes",
			answer.status, answer.code, answer.retryAfter)
	}

	requireRead(t, "step 3: B reads pulls/4 (Y)", readProxyThrough(t, pair.b, "pulls/4"))
	requireLimited(t, "step 3: B reads issues/5, which X refuses", readProxyThrough(t, pair.b, "issues/5"), xReset)
	refusals("step 3", windowX, 2)
	requireLimited(t, "step 3: B reads issues/6, held by X's refusal", readProxyThrough(t, pair.b, "issues/6"), xReset)
	refusals("step 3", windowX, 2)

	github.windows.Set(windowY, githubratetest.RateWindow{Used: twoWindowLimit, Limit: twoWindowLimit, Reset: yReset})
	requireLimited(t, "step 4: A reads pulls/7, which Y refuses", readProxyThrough(t, pair.a, "pulls/7"), yReset)
	refusals("step 4", windowY, 1)
	requireLimited(t, "step 4: B reads pulls/8, held by Y's refusal", readProxyThrough(t, pair.b, "pulls/8"), yReset)
	refusals("step 4", windowY, 1)
	heldRows("step 4", windowScope(xReset), windowScope(yReset))

	for _, process := range []struct {
		who      string
		p        *dispatchProcess
		onX, onY int
	}{
		{"A", pair.a, 1, 3},
		{"B", pair.b, 1, 1},
	} {
		line := lastMinuteLine(t, process.p, process.who, xReset)
		windows, _ := readingWindows(t, line, "core_windows")
		x, namesX := windowResetAt(windows, xReset)
		y, namesY := windowResetAt(windows, yReset)
		if !namesX || !namesY || x.Own["proxy"] != process.onX || y.Own["proxy"] != process.onY {
			t.Errorf("%s's line in X's last minute has core_windows %+v, want X (%s) with own.proxy %d and Y (%s) with own.proxy %d: %v",
				process.who, windows, xReset.UTC().Format(time.RFC3339), process.onX, yReset.UTC().Format(time.RFC3339), process.onY, line)
		}
		own, _ := line.Attrs["core_own"].(map[string]any)
		proxy, _ := own["proxy"].(json.Number)
		count, err := proxy.Float64()
		if err != nil || count != float64(process.onX+process.onY) {
			t.Errorf("%s's line in X's last minute has core_own %v, want proxy %d, the sum over both windows: %v",
				process.who, line.Attrs["core_own"], process.onX+process.onY, line)
		}
	}

	testwait.Until(t, "2 s past X's reset, "+xReset.UTC().Format(time.RFC3339), func() (time.Time, bool) {
		now := time.Now()
		return now, !now.Before(xReset.Add(2 * time.Second))
	})
	requireRead(t, "step 6: A reads issues/10 after X's reset", readProxyThrough(t, pair.a, "issues/10"))
	if !slices.Contains(github.proxiedReads(), "GET /repos/acme/web/issues/10") {
		t.Errorf("step 6: GitHub was not sent A's issues/10, which answered 200: %v", github.proxiedReads())
	}
	if !time.Now().Before(yReset) {
		t.Fatalf("step 6 reached Y's reset (%s) before B's pulls/11: the runner was too slow for the row", yReset.UTC().Format(time.RFC3339))
	}
	requireLimited(t, "step 6: B reads pulls/11 before Y's reset", readProxyThrough(t, pair.b, "pulls/11"), yReset)
	heldRows("step 6, X's row ended on its own", windowScope(yReset))

	for _, process := range []struct {
		who string
		p   *dispatchProcess
		onY int
	}{{"A", pair.a, 3}, {"B", pair.b, 1}} {
		line := lastMinuteLine(t, process.p, process.who, yReset)
		windows, _ := readingWindows(t, line, "core_windows")
		if y, namesY := windowResetAt(windows, yReset); !namesY || y.Own["proxy"] != process.onY {
			t.Errorf("%s's line in Y's last minute has core_windows %+v, want Y (%s) with own.proxy %d: %v",
				process.who, windows, yReset.UTC().Format(time.RFC3339), process.onY, line)
		}
	}

	if got, want := github.proxiedReads(), []string{
		"GET /repos/acme/web/pulls/1", "GET /repos/acme/web/issues/1", "GET /repos/acme/web/pulls/3",
		"GET /repos/acme/web/pulls/4", "GET /repos/acme/web/issues/5", "GET /repos/acme/web/pulls/7",
		"GET /repos/acme/web/issues/10",
	}; !slices.Equal(got, want) {
		t.Errorf("GitHub was sent the proxies' reads %v, want %v: no held read is sent", got, want)
	}

	for _, want := range []struct {
		who    string
		p      *dispatchProcess
		reset  time.Time
		route  string
		logged bool
	}{
		{"A", pair.a, xReset, "GET /repos/{owner}/{repo}/issues/{id}", true},
		{"A", pair.a, yReset, "GET /repos/{owner}/{repo}/pulls/{id}", true},
		{"B", pair.b, xReset, "GET /repos/{owner}/{repo}/issues/{id}", true},
		{"B", pair.b, yReset, "GET /repos/{owner}/{repo}/pulls/{id}", false},
	} {
		refused := logLine(windowRefusedMsg, "scope", windowScope(want.reset))
		if want.logged {
			full := refused.with("caller", "proxy", "resource", "core", "reset", want.reset.UTC().Format(time.RFC3339), "route", want.route).
				at("WARNING").where("a wait", func(line dispatchlog.Line) bool {
				_, found := line.Field("wait")
				return found
			})
			if lines := windowLogLines(want.p, full); len(lines) != 1 {
				t.Errorf("%s logged %d lines %s, want 1:\n%s", want.who, len(lines), full, want.p.Output.String())
			}
		}
		if !want.logged {
			if lines := windowLogLines(want.p, refused); len(lines) != 0 {
				t.Errorf("%s logged a refusal on a window it never met: %+v", want.who, lines)
			}
		}
	}
	for _, process := range []struct {
		who string
		p   *dispatchProcess
	}{{"A", pair.a}, {"B", pair.b}} {
		if lines := windowLogLines(process.p, logLine("github_rate_conflict")); len(lines) != 0 {
			t.Errorf("%s logged github_rate_conflict lines, which name the other window as no reading does now: %+v", process.who, lines)
		}
	}
}

// windowLogLines is each line the process logged that want holds, in the server's one log form.
func windowLogLines(p *dispatchProcess, want lineWant) []dispatchlog.Line {
	var held []dispatchlog.Line
	for _, line := range p.linesOf(p.Output.String()) {
		if want.holds(line) {
			held = append(held, line)
		}
	}
	return held
}
