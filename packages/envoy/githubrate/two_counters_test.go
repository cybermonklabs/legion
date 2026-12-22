package githubrate_test

import (
	"bytes"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// GitHub answers one installation's calls from two core counters at once, each with its own used
// count and its own reset, and which one answers depends on the endpoint, not on the token: here
// GET .../actions/workflows meets one counter and GET .../commits the other, each counter rising by
// one per call sent to it. Every answered call is one of the process's own calls on the
// installation, and the reading's answer from either counter is that counter's reading.
func TestEveryLiveCounterOfAnInstallationCountsItsCalls(t *testing.T) {
	now := time.Date(2026, 12, 18, 2, 28, 0, 0, time.UTC)
	x := time.Date(2026, 12, 18, 2, 29, 54, 0, time.UTC)
	y := time.Date(2026, 12, 18, 3, 16, 7, 0, time.UTC)
	used := map[time.Time]int{x: 198, y: 14}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reset := x
		if strings.HasSuffix(r.URL.Path, "/commits") {
			reset = y
		}
		used[reset]++
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "12350")
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(used[reset]))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(github.Close)
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	counter.Register("ghs_one", "77")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	for _, call := range []struct{ caller, path string }{
		{"ci_reconcile", "/repos/sjawhar/dockerfiles/actions/workflows"},
		{"api", "/repos/sjawhar/dockerfiles/commits"},
		{"ci_reconcile", "/repos/sjawhar/dockerfiles/actions/workflows"},
		{"api", "/repos/sjawhar/dockerfiles/commits"},
	} {
		request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), call.caller), http.MethodGet, github.URL+call.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_one")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	core, _ := counter.Own("77")
	if want := map[string]int{"ci_reconcile": 2, "api": 2}; !maps.Equal(core, want) {
		t.Errorf("own core calls = %v, want %v: every answered call, whichever counter answered it", core, want)
	}
	held, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: 17, Limit: 12350, Reset: y})
	if err != nil || !held.Reset.Equal(y) || held.Used != 17 {
		t.Errorf("the reading of the second counter = %+v, %v; want used 17, reset %s, no conflict", held, err, y.Format(time.TimeOnly))
	}
	windows := snapshotWindows(counter, "77", githubrate.Core)
	if len(windows) != 2 || !windows[0].Reset.Equal(x) || windows[0].Used != 200 || windows[0].Own["ci_reconcile"] != 2 ||
		!windows[1].Reset.Equal(y) || windows[1].Used != 17 || windows[1].Own["api"] != 2 {
		t.Errorf("windows = %+v, want X (used 200, ci_reconcile 2) and Y (used 17, api 2)", windows)
	}
	var line bytes.Buffer
	githubrate.Write(slog.New(slog.NewJSONHandler(&line, nil)), githubrate.Reading{Program: "dispatch", InstallationID: "77", Core: held, CoreWindows: windows})
	if !strings.Contains(line.String(), `"core_windows":[{`) || strings.Count(line.String(), `"reset":`) != 2 {
		t.Errorf("the reading line does not carry both counters: %s", line.String())
	}
}

// routedGitHub is a GitHub stand-in that answers each request from the core window its route
// names (route), each window with the used count and reset set for it: one call raises that
// window's used count by one, and an answer may be made idle (used 0) or to name no reset.
type routedGitHub struct {
	mu      sync.Mutex
	route   func(path string) string
	windows map[string]*routedWindow
}

type routedWindow struct {
	used  int
	reset time.Time
	// idle answers used 0 without counting the call; noReset leaves X-RateLimit-Reset out.
	idle, noReset bool
}

func newRoutedGitHub(t *testing.T, route func(string) string, windows map[string]*routedWindow) (*routedGitHub, *httptest.Server) {
	t.Helper()
	github := &routedGitHub{route: route, windows: windows}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		github.mu.Lock()
		window := github.windows[github.route(r.URL.Path)]
		used := 0
		if !window.idle {
			window.used++
			used = window.used
		}
		reset, noReset := window.reset, window.noReset
		github.mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(used))
		if !noReset {
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		}
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(server.Close)
	return github, server
}

// set changes window name under the stand-in's lock.
func (g *routedGitHub) set(name string, change func(*routedWindow)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g.windows[name])
}

// callAs sends GET path to server with the token of one installation, under caller.
func callAs(t *testing.T, client *http.Client, server *httptest.Server, path, caller string) {
	t.Helper()
	request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), caller), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_one")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
}

// wantOwn requires counter's own core calls of installation 77 to be want.
func wantOwn(t *testing.T, counter *githubrate.Counter, what string, want map[string]int) {
	t.Helper()
	core, _ := counter.Own("77")
	if !maps.Equal(core, want) {
		t.Fatalf("%s: own core calls = %v, want %v", what, core, want)
	}
}

// wantResets requires the live core windows of installation 77 to be those of resets, in
// that order.
func wantResets(t *testing.T, counter *githubrate.Counter, what string, resets ...time.Time) []githubrate.Window {
	t.Helper()
	windows := snapshotWindows(counter, "77", githubrate.Core)
	if windows == nil {
		t.Fatalf("%s: Snapshot answered nil core windows, want an empty list where none is live", what)
	}
	got := make([]string, 0, len(windows))
	for _, window := range windows {
		got = append(got, window.Reset.Format(time.TimeOnly))
	}
	want := make([]string, 0, len(resets))
	for _, reset := range resets {
		want = append(want, reset.Format(time.TimeOnly))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s: live windows reset at %v, want %v (%+v)", what, got, want, windows)
	}
	return windows
}

// snapshotWindows is installation's live windows of counter, core or graphql, as the Counter's
// Snapshot answers them.
func snapshotWindows(c *githubrate.Counter, installation, counter string) []githubrate.Window {
	core, graphql, _, _ := c.Snapshot(installation)
	if counter == githubrate.GraphQL {
		return graphql
	}
	return core
}

// Two windows of one counter each count their own calls, and each window's calls leave at its own
// reset, not at the other's. At 02:28:00Z window X resets at 02:29:54Z and window Y at 03:16:07Z;
// GitHub sends /actions/workflows to X and /commits to Y. At 02:30:00Z X's route answers X's next
// window, X', which resets at 03:30:07Z; at 03:16:08Z Y has reset, and X' alone is live.
func TestEachWindowCountsItsCallsUntilItsOwnReset(t *testing.T) {
	now := time.Date(2026, 12, 18, 2, 28, 0, 0, time.UTC)
	x := time.Date(2026, 12, 18, 2, 29, 54, 0, time.UTC)
	y := time.Date(2026, 12, 18, 3, 16, 7, 0, time.UTC)
	nextX := time.Date(2026, 12, 18, 3, 30, 7, 0, time.UTC)
	github, server := newRoutedGitHub(t, func(path string) string {
		if strings.HasSuffix(path, "/commits") {
			return "Y"
		}
		return "X"
	}, map[string]*routedWindow{"X": {used: 198, reset: x}, "Y": {used: 14, reset: y}})
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	counter.Register("ghs_one", "77")
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}
	const workflows, commits = "/repos/sjawhar/dockerfiles/actions/workflows", "/repos/sjawhar/dockerfiles/commits"
	for range 2 {
		callAs(t, client, server, workflows, "ci_reconcile")
		callAs(t, client, server, commits, "api")
	}
	wantOwn(t, counter, "at 02:28:00Z", map[string]int{"ci_reconcile": 2, "api": 2})
	windows := wantResets(t, counter, "at 02:28:00Z", x, y)
	if windows[0].Own["ci_reconcile"] != 2 || windows[1].Own["api"] != 2 || windows[0].Used != 200 || windows[1].Used != 16 {
		t.Fatalf("at 02:28:00Z the windows are %+v, want X used 200 with ci_reconcile 2 and Y used 16 with api 2", windows)
	}

	now = time.Date(2026, 12, 18, 2, 30, 0, 0, time.UTC)
	github.set("X", func(w *routedWindow) { w.used, w.reset = 0, nextX })
	callAs(t, client, server, workflows, "ci_reconcile")
	wantOwn(t, counter, "at 02:30:00Z, X reset and X' opened", map[string]int{"api": 2, "ci_reconcile": 1})
	wantResets(t, counter, "at 02:30:00Z", y, nextX)

	now = time.Date(2026, 12, 18, 3, 16, 8, 0, time.UTC)
	wantOwn(t, counter, "at 03:16:08Z, Y reset", map[string]int{"ci_reconcile": 1})
	wantResets(t, counter, "at 03:16:08Z", nextX)
}

// An answer that names no window opens none. An idle answer (X-RateLimit-Used 0) counts in
// the window its reset matches, else in the only live window, else in none, and moves no window's
// reset or used count. A non-idle answer with no reset counts in the only live window, else in
// none.
func TestAnAnswerThatNamesNoWindowOpensNone(t *testing.T) {
	start := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	now := start
	x, y := start.Add(50*time.Minute), start.Add(20*time.Minute)
	github, server := newRoutedGitHub(t, func(path string) string {
		_, name, _ := strings.Cut(path, "/window/")
		return name
	}, map[string]*routedWindow{"X": {used: 10, reset: x}, "Y": {used: 300, reset: y}, "other": {}})
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	counter.Register("ghs_one", "77")
	client := &http.Client{Transport: counter.Transport(server.URL, nil)}

	// With no window live, a non-idle answer that names no reset counts in none and opens none, and
	// a reading of one is an error, not a window that never resets.
	github.set("other", func(w *routedWindow) { w.noReset, w.used = true, 40 })
	callAs(t, client, server, "/window/other", "no_reset")
	wantOwn(t, counter, "a no-reset answer with no window live", map[string]int{})
	wantResets(t, counter, "a no-reset answer with no window live")
	if _, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: 41, Limit: 15000}); err == nil {
		t.Fatalf("a reading that names no reset with no window live is no error")
	}
	github.set("other", func(w *routedWindow) { w.noReset, w.used = false, 0 })

	callAs(t, client, server, "/window/X", "x")
	wantResets(t, counter, "X opened", x)

	// With X alone live, an idle answer whose reset an hour ahead matches no window counts in X.
	github.set("other", func(w *routedWindow) { w.idle, w.reset = true, now.Add(59*time.Minute+59*time.Second) })
	callAs(t, client, server, "/window/other", "idle")
	wantOwn(t, counter, "an idle answer while X alone is live", map[string]int{"x": 1, "idle": 1})
	if windows := wantResets(t, counter, "an idle answer while X alone is live", x); windows[0].Own["idle"] != 1 || windows[0].Used != 11 {
		t.Fatalf("X after the idle answer = %+v, want its own used count 11 and the idle call in it", windows[0])
	}

	callAs(t, client, server, "/window/Y", "y")
	wantResets(t, counter, "Y opened", y, x)

	// An idle answer whose reset matches neither window counts in none and opens none.
	github.set("other", func(w *routedWindow) { w.reset = start.Add(70 * time.Minute) })
	callAs(t, client, server, "/window/other", "idle")
	wantOwn(t, counter, "an idle answer that matches neither window", map[string]int{"x": 1, "idle": 1, "y": 1})
	wantResets(t, counter, "an idle answer that matches neither window", y, x)

	// An idle answer whose reset lies 2 minutes after Y's counts in Y and moves neither its reset
	// nor its used count.
	github.set("other", func(w *routedWindow) { w.reset = y.Add(2 * time.Minute) })
	callAs(t, client, server, "/window/other", "idle")
	wantOwn(t, counter, "an idle answer 2 minutes after Y's reset", map[string]int{"x": 1, "idle": 2, "y": 1})
	if windows := wantResets(t, counter, "an idle answer 2 minutes after Y's reset", y, x); windows[0].Own["idle"] != 1 || windows[0].Used != 301 {
		t.Fatalf("Y after the idle answer = %+v, want reset %s, used 301 and the idle call in it", windows[0], y.Format(time.TimeOnly))
	}

	// With X and Y live, a non-idle answer that names no reset counts in neither and opens none.
	github.set("other", func(w *routedWindow) { w.idle, w.noReset, w.used = false, true, 40 })
	callAs(t, client, server, "/window/other", "no_reset")
	wantOwn(t, counter, "a no-reset answer while two windows are live", map[string]int{"x": 1, "idle": 2, "y": 1})
	wantResets(t, counter, "a no-reset answer while two windows are live", y, x)

	// With Y gone, the same answer counts in X, the only live window.
	now = y.Add(time.Second)
	callAs(t, client, server, "/window/other", "no_reset")
	wantOwn(t, counter, "a no-reset answer while X alone is live", map[string]int{"x": 1, "idle": 1, "no_reset": 1})
	wantResets(t, counter, "a no-reset answer while X alone is live", x)
}

// graphQLAnswers is a GitHub that answers every request on the GraphQL counter of one window, each
// answer's used count 5 above the last, as each query costs 5 points, with no network between.
type graphQLAnswers struct {
	mu    sync.Mutex
	used  int
	reset time.Time
}

func (g *graphQLAnswers) RoundTrip(*http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.used += 5
	used := g.used
	g.mu.Unlock()
	header := http.Header{}
	header.Set("X-RateLimit-Resource", githubrate.GraphQL)
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset.Unix(), 10))
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
}

// A reading's windows, its GraphQL points and its point bound are one reading of the Counter
// (Snapshot): a line's own counts are summed from the windows it writes, and its points and bound
// are those of the calls those windows hold. One caller queries without pause, each query 5
// points, while the reading snapshots: in every snapshot the points are 5 for each counted query
// after the window's first, whose whole used count is the bound instead. A reading that took the
// points and the windows in two reads would, now and then, hold a query in one and not the other.
// The sequential part pins what Snapshot answers.
func TestASnapshotsPointsAreThoseOfTheCallsItsWindowsHold(t *testing.T) {
	github := &graphQLAnswers{used: 100, reset: time.Now().Add(time.Hour)}
	counter := githubrate.NewCounter()
	counter.Register("ghs_one", "77")
	client := &http.Client{Transport: counter.Transport("https://api.github.invalid", github)}
	query := func() {
		request, err := http.NewRequestWithContext(githubrate.WithCaller(t.Context(), "merge_window"), http.MethodPost, "https://api.github.invalid/graphql", nil)
		if err != nil {
			t.Error(err)
			return
		}
		request.Header.Set("Authorization", "Bearer ghs_one")
		response, err := client.Do(request)
		if err != nil {
			t.Error(err)
			return
		}
		_ = response.Body.Close()
	}
	for range 3 {
		query()
	}
	core, graphql, points, bound := counter.Snapshot("77")
	if len(core) != 0 || len(graphql) != 1 ||
		!maps.Equal(points, map[string]int{"merge_window": 10}) || !maps.Equal(bound, map[string]int{"merge_window": 105}) ||
		!maps.Equal(githubrate.OwnOf(graphql), map[string]int{"merge_window": 3}) {
		t.Fatalf("Snapshot = core %+v, graphql %+v, points %v, bound %v; want no core window, one GraphQL window of 3 queries measuring 10 points and bounding 105",
			core, graphql, points, bound)
	}
	if empty, emptyGraphQL, emptyPoints, emptyBound := counter.Snapshot("88"); empty == nil || emptyGraphQL == nil || emptyPoints == nil || emptyBound == nil {
		t.Fatalf("a Snapshot of an installation with no window answered nil, want empty")
	}

	done := make(chan struct{})
	var querying sync.WaitGroup
	querying.Go(func() {
		for {
			select {
			case <-done:
				return
			default:
				query()
			}
		}
	})
	// Sample only while queries land: wait for the first, and count those counted during sampling.
	for githubrate.OwnOf(snapshotWindows(counter, "77", githubrate.GraphQL))["merge_window"] == 3 {
		runtime.Gosched()
	}
	_, sampleStart, _, _ := counter.Snapshot("77")
	start := githubrate.OwnOf(sampleStart)["merge_window"]
	// Sample at least 20000 snapshots and until at least 1000 queries landed among them, giving
	// way to the querier now and then so a descheduled writer cannot end the sampling early.
	mismatched, snapshots, landed := 0, 0, 0
	for deadline := time.Now().Add(20 * time.Second); (snapshots < 20000 || landed < 1000) && time.Now().Before(deadline); snapshots++ {
		_, graphql, points, bound := counter.Snapshot("77")
		own := githubrate.OwnOf(graphql)["merge_window"]
		if points["merge_window"] != 5*(own-1) || bound["merge_window"] != 105 {
			mismatched++
			if mismatched == 1 {
				t.Errorf("a snapshot holds %d queries, %d points and a bound of %d, want %d and 105: the points are not those of the queries its windows hold", own, points["merge_window"], bound["merge_window"], 5*(own-1))
			}
		}
		landed = own - start
		if snapshots%256 == 0 {
			runtime.Gosched()
		}
	}
	close(done)
	querying.Wait()
	if landed < 1000 {
		t.Fatalf("only %d queries landed while %d snapshots sampled for 20 s, too few to race the snapshot", landed, snapshots)
	}
	if mismatched > 0 {
		t.Errorf("%d of %d snapshots held a query in their windows and not in their points, or the other way (%d queries landed while sampling)", mismatched, snapshots, landed)
	}
}

// A counter has as many live windows as GitHub's answers name, three here, and an answer whose reset
// lies within ResetDrift of two windows' first resets goes to the nearer one, the earlier first reset
// on a tie, whatever order the windows opened in.
func TestAnAnswerGoesToTheNearestOfEveryLiveWindow(t *testing.T) {
	now := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	a, b, c := now.Add(20*time.Minute), now.Add(26*time.Minute), now.Add(50*time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return now })
	observe := func(used int, reset time.Time) githubrate.Bucket {
		t.Helper()
		held, err := counter.Observe("77", githubrate.Core, githubrate.Bucket{Used: used, Limit: 15000, Reset: reset})
		if err != nil {
			t.Fatalf("Observe(used %d, reset %s): %v", used, reset.Format(time.TimeOnly), err)
		}
		return held
	}
	// B opens before A, so the tie below is not won by the order of opening.
	observe(100, b)
	observe(10, a)
	observe(500, c)
	if windows := snapshotWindows(counter, "77", githubrate.Core); len(windows) != 3 {
		t.Fatalf("three answers on three resets opened %d windows %+v, want 3", len(windows), windows)
	}
	// 4 minutes after A's first reset, 2 before B's: B's.
	if held := observe(101, a.Add(4*time.Minute)); held.Used != 101 {
		t.Fatalf("an answer 4 min after A and 2 before B went to the window used %d, want B's (101)", held.Used)
	}
	// The midpoint, 3 minutes from each: A's, the earlier first reset.
	if held := observe(11, a.Add(3*time.Minute)); held.Used != 11 {
		t.Fatalf("an answer at the midpoint of A and B went to the window used %d, want A's (11)", held.Used)
	}
	windows := snapshotWindows(counter, "77", githubrate.Core)
	if len(windows) != 3 || windows[0].Used != 11 || windows[1].Used != 101 || windows[2].Used != 500 {
		t.Fatalf("windows = %+v, want A used 11, B used 101 and C used 500", windows)
	}
}
