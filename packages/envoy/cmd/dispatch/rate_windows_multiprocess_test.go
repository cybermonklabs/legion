//go:build multiprocess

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
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/githubratetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── two rate windows of one installation across the processes ───────────

// The two REST windows of installation 77 the stand-in keeps, as GitHub keeps several counters of
// one installation at once, the endpoint choosing which one charges a call: X takes the issue reads
// and the rate reading's workflows read, Y the pull request reads and the repository listing.
const (
	windowX = "X"
	windowY = "Y"

	// twoWindowLimit is each window's limit.
	twoWindowLimit = 5000
	// twoWindowTokenPrefix starts every installation token the stand-in mints.
	twoWindowTokenPrefix = "ghs_windows_"
	// twoWindowInstallation is the installation's id as Dispatch writes it in a line and a scope.
	twoWindowInstallation = "77"
)

// The stand-in's windows reset at these spans after the row's start. X resets 240 s in, so both
// processes' first lines and steps 1-4 have three minutes before X's last minute even on a loaded
// runner. Y resets 5 min 30 s after X: more than the five minutes (githubrate's ResetDrift) within
// which a reset is the same window, so the Counter keeps X and Y apart, and a route whose last
// answer named X is not held by Y's row once X has reset.
const (
	windowXResetsAfter = 240 * time.Second
	windowYResetsAfter = windowXResetsAfter + 5*time.Minute + 30*time.Second
)

// windowRefusedMsg is the WARN line Dispatch writes for each refusal it records under one rate
// window (githubapp's recordRESTLimit).
const windowRefusedMsg = "dispatch githubapp: GitHub refused a call on one rate window; calls whose last answer named that window wait for the recorded hold to end"

// lastMinuteLate is how long after a window's reset the row still looks for that window's
// last-minute line, which the process writes before the reset and the row reads from its output.
const lastMinuteLate = 30 * time.Second

// twoWindowGitHub is the GitHub both processes call: acme/web under installation 77 of the account
// acme, whose REST calls with an installation token are charged to one of two windows
// (githubratetest.RateWindows), and the App's own calls, which no window charges.
type twoWindowGitHub struct {
	server  *httptest.Server
	windows *githubratetest.RateWindows

	// yReset is Y's reset as the row starts, which GET /rate_limit names for core; graphQLReset
	// is the idle GraphQL counter's reset it names.
	yReset, graphQLReset time.Time

	mu         sync.Mutex
	minted     int
	tokenReads []string
}

// startTwoWindowGitHub serves X and Y with their resets: X unused, Y used 100, as the row starts.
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

// twoWindowRoute names the window that charges a request with one of the installation's tokens: X
// for an issue read and the workflows read, Y for a pull request read and the repository listing,
// and no window ("") for anything else, GET /rate_limit among it, which costs nothing.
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

// rateLimitCore is the core counter GET /rate_limit names: Y, though the calls the workflows read
// charges land on X. It names Y's figures as the row starts; the reading reads core from the
// workflows read's headers and only GraphQL from this body.
func (g *twoWindowGitHub) rateLimitCore() map[string]any {
	return map[string]any{"limit": twoWindowLimit, "used": 100, "remaining": twoWindowLimit - 100, "reset": g.yReset.Unix()}
}

// serveApp answers the App's own calls, which its JWT signs and no installation pays for, as
// startRateLimitGitHub and serverRateGitHub answer them: the installation covering acme/web, the
// App's installations (77 alone), a new token at each mint, the App itself and its webhook's
// deliveries (none).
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

// proxiedReads is every issue and pull request read GitHub was sent under the installation's
// tokens, by either process, in the order it got them: the GitHub proxy's reads, which nothing
// else of either process makes.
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

// windowScope is the scope Dispatch records a refusal of the core window that resets at reset
// under (githubapp.WindowScope of installation 77's scope).
func windowScope(reset time.Time) string {
	return "installation:" + twoWindowInstallation + "/core/" + strconv.FormatInt(reset.Unix(), 10)
}

// readingWindow is one entry of a reading line's core_windows or graphql_windows.
type readingWindow struct {
	Used  int            `json:"used"`
	Limit int            `json:"limit"`
	Reset time.Time      `json:"reset"`
	Own   map[string]int `json:"own"`
}

// readingWindows is the line's field (core_windows or graphql_windows) decoded, and false where
// the line has no such field.
func readingWindows(t *testing.T, line map[string]any, field string) ([]readingWindow, bool) {
	t.Helper()
	raw, present := line[field]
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

// windowResetAt is the entry of windows whose reset lies within 2 s of reset, and false where none
// does.
func windowResetAt(windows []readingWindow, reset time.Time) (readingWindow, bool) {
	for _, window := range windows {
		if window.Reset.Sub(reset).Abs() <= 2*time.Second {
			return window, true
		}
	}
	return readingWindow{}, false
}

// lastMinuteLine is the first line of installation 77 p wrote with before_reset true in the last
// minute before reset, by the line's own time. It fails the test once reset is lastMinuteLate past
// with no such line, naming who (A or B). It waits with Until, not Eventually: the line can come
// minutes after the call (X's last minute begins three minutes into the row, Y's four and a half
// minutes after X's reset), past Eventually's one minute.
func lastMinuteLine(t *testing.T, p *dispatchProcess, who string, reset time.Time) map[string]any {
	t.Helper()
	what := fmt.Sprintf("%s's before_reset line of installation 77 in the last minute before %s", who, reset.UTC().Format(time.RFC3339))
	return testwait.Until(t, what, func() (map[string]any, bool) {
		for line := range strings.Lines(p.Output.String()) {
			// A line still being written has no newline yet; the next look reads it whole.
			if !strings.HasSuffix(line, "\n") || !strings.HasPrefix(line, "{") || !strings.Contains(line, `"msg":"`+githubrate.Msg+`"`) {
				continue
			}
			decoded := logtest.JSONLines(t, line)[0]
			stamp, _ := decoded["time"].(string)
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err == nil && decoded["installation_id"] == twoWindowInstallation && decoded["before_reset"] == true &&
				!at.Before(reset.Add(-githubrate.LastMinute)) && at.Before(reset) {
				return decoded, true
			}
		}
		if time.Now().After(reset.Add(lastMinuteLate)) {
			t.Fatalf("%s wrote no before_reset line of installation 77 in the last minute before %s:\n%s",
				who, reset.UTC().Format(time.RFC3339), p.Output.String())
		}
		return nil, false
	})
}

// proxyAnswer is one read through a process's GitHub proxy, and when the row sent it.
type proxyAnswer struct {
	status           int
	retryAfter, code string
	sent             time.Time
}

// readThrough sends GET /api/github/rest/repos/acme/web/<item> to p's GitHub proxy.
func readThrough(t *testing.T, p *dispatchProcess, item string) proxyAnswer {
	t.Helper()
	sent := time.Now()
	status, retryAfter, code := p.proxyRead(t, "/api/github/rest/repos/acme/web/"+item)
	return proxyAnswer{status: status, retryAfter: retryAfter, code: code, sent: sent}
}

// requireRead fails the test unless the read was answered 200.
func requireRead(t *testing.T, step string, answer proxyAnswer) {
	t.Helper()
	if answer.status != http.StatusOK {
		t.Fatalf("%s: status %d code %q, want 200", step, answer.status, answer.code)
	}
}

// requireLimited fails the test unless the read was answered 503 GITHUB_RATE_LIMITED, and checks
// its Retry-After is at least a second and at most the seconds left to reset, the reset of the
// window that refused it, when the row sent it. A second more is allowed: the ledger stamps a
// limit's end by the database's clock a few milliseconds after the process read GitHub's reset,
// which can round a held read's wait up past that whole second. An installation-wide wait, an hour,
// is far past it.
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
	// The binary, the database and NATS come first, so the windows' resets count from a moment
	// that leaves the processes' start alone to fit before X's last minute.
	cmdtest.Build(t, "envoy-dispatch", serverTag)
	pair := newPair(t)
	start := time.Now().Truncate(time.Second)
	xReset, yReset := start.Add(windowXResetsAfter), start.Add(windowYResetsAfter)
	github := startTwoWindowGitHub(t, xReset, yReset)
	env := githubAppEnv(t, github.server.URL)
	env["DISPATCH_TEST_RATE_READING_BEFORE_RESET"] = "60s"
	pair.start(t, env)

	// Each process's first pass reads the repository listing (Y) and the workflows (X).
	for _, process := range []struct {
		who string
		p   *dispatchProcess
	}{{"A", pair.a}, {"B", pair.b}} {
		first := serverReading(t, process.p, process.who+"'s first reading of installation 77", func(line map[string]any) bool {
			return line["installation_id"] == twoWindowInstallation
		})
		if first["error"] != nil {
			t.Fatalf("%s's first reading failed: %v", process.who, first)
		}
		windows, present := readingWindows(t, first, "core_windows")
		_, namesX := windowResetAt(windows, xReset)
		_, namesY := windowResetAt(windows, yReset)
		if !present || len(windows) != 2 || !namesX || !namesY {
			t.Errorf("%s's first line has core_windows %v (present %t), want X (reset %s, its workflows read) and Y (reset %s, its repository listing): %v",
				process.who, windows, present, xReset.UTC().Format(time.RFC3339), yReset.UTC().Format(time.RFC3339), first)
		}
		if first["core_reset"] != xReset.UTC().Format(time.RFC3339) {
			t.Errorf("%s's first line has core_reset %v, want X's %s, the window its own workflows read named: %v",
				process.who, first["core_reset"], xReset.UTC().Format(time.RFC3339), first)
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
	// heldRows is the rows of installation 77 in force in the shared ledger, the one that ends first
	// first: its own and its windows'. A refusal on one window is that window's row alone, never the
	// installation's, and each row ends on its own.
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

	// Step 1. X refuses A's issue read.
	requireRead(t, "step 1: A reads pulls/1 (Y)", readThrough(t, pair.a, "pulls/1"))
	requireLimited(t, "step 1: A reads issues/1, which X refuses", readThrough(t, pair.a, "issues/1"), xReset)
	refusals("step 1", windowX, 1)
	heldRows("step 1", windowScope(xReset))

	// Step 2. A's next issue read is held, and its pull request read is sent.
	requireLimited(t, "step 2: A reads issues/2, held by X's refusal", readThrough(t, pair.a, "issues/2"), xReset)
	refusals("step 2", windowX, 1)
	if answer := readThrough(t, pair.a, "pulls/3"); answer.status != http.StatusOK {
		t.Fatalf("step 2: A reads pulls/3 (Y, which GitHub has not refused): status %d code %q Retry-After %q, want 200: the installation is held, not X's routes",
			answer.status, answer.code, answer.retryAfter)
	}

	// Step 3. B has no memory of the issue route: its first issue read is sent and refused, and
	// holds its next.
	requireRead(t, "step 3: B reads pulls/4 (Y)", readThrough(t, pair.b, "pulls/4"))
	requireLimited(t, "step 3: B reads issues/5, which X refuses", readThrough(t, pair.b, "issues/5"), xReset)
	refusals("step 3", windowX, 2)
	requireLimited(t, "step 3: B reads issues/6, held by X's refusal", readThrough(t, pair.b, "issues/6"), xReset)
	refusals("step 3", windowX, 2)

	// Step 4. Y reaches its limit too: A's pull request read is refused, and B's is held by B's own
	// memory of pulls/4, though Y never refused B.
	github.windows.Set(windowY, githubratetest.RateWindow{Used: twoWindowLimit, Limit: twoWindowLimit, Reset: yReset})
	requireLimited(t, "step 4: A reads pulls/7, which Y refuses", readThrough(t, pair.a, "pulls/7"), yReset)
	refusals("step 4", windowY, 1)
	requireLimited(t, "step 4: B reads pulls/8, held by Y's refusal", readThrough(t, pair.b, "pulls/8"), yReset)
	refusals("step 4", windowY, 1)
	heldRows("step 4", windowScope(xReset), windowScope(yReset))

	// Step 5. Each process writes a line in X's last minute naming both windows with its own
	// proxy calls on each, and core_own their sum.
	for _, process := range []struct {
		who      string
		p        *dispatchProcess
		onX, onY int
	}{
		// A: issues/1 (refused, but answered) on X; pulls/1, pulls/3 and pulls/7 on Y.
		{"A", pair.a, 1, 3},
		// B: issues/5 on X; pulls/4 on Y.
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
		if own, _ := line["core_own"].(map[string]any); own["proxy"] != float64(process.onX+process.onY) {
			t.Errorf("%s's line in X's last minute has core_own %v, want proxy %d, the sum over both windows: %v",
				process.who, line["core_own"], process.onX+process.onY, line)
		}
	}

	// Step 6. After X's reset the stand-in starts X again, and the hold ends at the window's own
	// reset though A's memory of the issue route still names the old window. Y still holds B. The
	// row waits until 2 s past X's reset, a grace for X's ledger row, whose end the database stamps a
	// few milliseconds past the reset (requireLimited). It sends nothing while it waits, and it waits
	// with Until, since step 5's lines can come a minute or more before that moment.
	testwait.Until(t, "2 s past X's reset, "+xReset.UTC().Format(time.RFC3339), func() (time.Time, bool) {
		now := time.Now()
		return now, !now.Before(xReset.Add(2 * time.Second))
	})
	requireRead(t, "step 6: A reads issues/10 after X's reset", readThrough(t, pair.a, "issues/10"))
	if !slices.Contains(github.proxiedReads(), "GET /repos/acme/web/issues/10") {
		t.Errorf("step 6: GitHub was not sent A's issues/10, which answered 200: %v", github.proxiedReads())
	}
	if !time.Now().Before(yReset) {
		t.Fatalf("step 6 reached Y's reset (%s) before B's pulls/11: the runner was too slow for the row", yReset.UTC().Format(time.RFC3339))
	}
	requireLimited(t, "step 6: B reads pulls/11 before Y's reset", readThrough(t, pair.b, "pulls/11"), yReset)
	heldRows("step 6, X's row ended on its own", windowScope(yReset))

	// Each process writes a line in Y's last minute too, which still names Y with its own calls.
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

	// The WARN line of each refusal a process's proxy met, one each, naming the window's resource,
	// reset and the refused route: A's on X and on Y, B's on X. B met no refusal on Y.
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
		scope := "scope=" + windowScope(want.reset)
		if want.logged {
			lines := want.p.logLines("level=WARN", windowRefusedMsg, scope, "caller=proxy", "resource=core",
				"reset="+want.reset.UTC().Format(time.RFC3339), "wait=", fmt.Sprintf("route=%q", want.route))
			if len(lines) != 1 {
				t.Errorf("%s logged %d WARN lines %q with %s, resource=core, its reset, a wait, route %q and caller=proxy, want 1:\n%s",
					want.who, len(lines), windowRefusedMsg, scope, want.route, want.p.Output.String())
			}
		}
		if !want.logged {
			if lines := want.p.logLines(windowRefusedMsg, scope); len(lines) != 0 {
				t.Errorf("%s logged a refusal on a window it never met: %q", want.who, lines)
			}
		}
	}
	// Neither process writes a github_rate_conflict line: an answer on another window than the one
	// a reading named is that window's own, which the reading lines name in core_windows.
	for _, process := range []struct {
		who string
		p   *dispatchProcess
	}{{"A", pair.a}, {"B", pair.b}} {
		if lines := process.p.logLines("github_rate_conflict"); len(lines) != 0 {
			t.Errorf("%s logged github_rate_conflict lines, which name the other window as no reading does now: %q", process.who, lines)
		}
	}
}
