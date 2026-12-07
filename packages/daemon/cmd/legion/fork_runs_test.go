package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// The rows of "Test rows: the run enumeration" (RE1 to RE5) of the plan of INFRA-8112's task
// controller-procedure, each named in its test's comment, against forkRunsGitHub, which answers a
// run search as GitHub's REST reference says it does: at most 1,000 results a search, pages past
// them empty, and total_count the search's true count.

const forkRunsTestHead = "4d61115b3740aa1b2c3d4e5f60718293a4b5c6d7"

// forkRunsNewest is the newest run's creation in every row.
var forkRunsNewest = time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)

// forkRunsSearch is one search the server answered: its created range ("" for none), its page,
// the total it reported, the runs it listed and the Authorization header it carried.
type forkRunsSearch struct {
	created       string
	page, total   int
	listed        []int64
	since, before time.Time
	authorization string
	// at is the read's clock when the server answered, where the row gives the server its clock.
	at time.Time
}

// forkRunsGitHub answers GET /repos/acme/widgets/actions/runs?head_sha=…&per_page=100&page=…
// [&created=<from>..<to>] from runs, newest first, as GitHub does. With ceiling set, it answers
// every search with 1,000 results or more instead, each page full: a head whose every slice keeps
// the ceiling, down to one second (RE5). at, where set, is the read's clock, which each answer
// records. emptied, where set, picks the pages it answers with no run, their total_count
// unchanged, as GitHub answers a page whose runs it no longer lists. raw, where set, is the body
// of every answer, status 200, in place of the page's run list.
type forkRunsGitHub struct {
	t       *testing.T
	runs    []forkRun
	ceiling bool
	at      func() time.Time
	emptied func(created string, page int) bool
	raw     string

	mu       sync.Mutex
	searches []forkRunsSearch
}

// forkRunsAt is one run at the head for each time, newest first, each with an id of its own.
func forkRunsAt(times ...time.Time) []forkRun {
	runs := make([]forkRun, len(times))
	for i, created := range times {
		id := int64(9_000_000_000 + i)
		conclusion := "success"
		runs[i] = forkRun{ID: id, Name: "ci-fork", Path: ".github/workflows/ci-fork.yaml", Event: "pull_request",
			Status: "completed", Conclusion: &conclusion, CreatedAt: created.UTC().Format(time.RFC3339),
			HTMLURL: "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(id, 10), HeadSHA: forkRunsTestHead}
	}
	slices.SortFunc(runs, func(a, b forkRun) int {
		if c := strings.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
			return c
		}
		return int(b.ID - a.ID)
	})
	return runs
}

func (g *forkRunsGitHub) answer(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/repos/acme/widgets/actions/runs" {
		return false
	}
	query := r.URL.Query()
	page, err := strconv.Atoi(query.Get("page"))
	if query.Get("head_sha") != forkRunsTestHead || query.Get("per_page") != "100" || err != nil || page < 1 {
		g.t.Errorf("the run search %q is not one of the head's, 100 a page", r.URL.RawQuery)
		http.Error(w, `{"message":"Validation Failed"}`, http.StatusUnprocessableEntity)
		return true
	}
	search := forkRunsSearch{created: query.Get("created"), page: page, authorization: r.Header.Get("Authorization")}
	if g.at != nil {
		search.at = g.at()
	}
	matching := g.runs
	if search.created != "" {
		from, to, ok := strings.Cut(search.created, "..")
		since, sinceErr := time.Parse(time.RFC3339, from)
		before, beforeErr := time.Parse(time.RFC3339, to)
		if !ok || sinceErr != nil || beforeErr != nil || before.Before(since) {
			g.t.Errorf("the created range %q is no <from>..<to> of RFC 3339 times", search.created)
			http.Error(w, `{"message":"Validation Failed"}`, http.StatusUnprocessableEntity)
			return true
		}
		search.since, search.before = since, before
		matching = slices.DeleteFunc(slices.Clone(g.runs), func(run forkRun) bool {
			created, _ := time.Parse(time.RFC3339, run.CreatedAt)
			return created.Before(since) || created.After(before)
		})
	}
	var listed []forkRun
	if g.ceiling {
		search.total = 5000
		for i := range forkRunsPerPage {
			listed = append(listed, forkRunsAt(forkRunsNewest)[0])
			listed[i].ID = int64(page*forkRunsPerPage + i)
		}
	} else {
		search.total = len(matching)
		visible := matching[:min(len(matching), forkRunsCeiling)]
		listed = visible[min(len(visible), (page-1)*forkRunsPerPage):min(len(visible), page*forkRunsPerPage)]
	}
	if g.emptied != nil && g.emptied(search.created, page) {
		listed = nil
	}
	for _, run := range listed {
		search.listed = append(search.listed, run.ID)
	}
	g.mu.Lock()
	g.searches = append(g.searches, search)
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if g.raw != "" {
		_, _ = w.Write([]byte(g.raw))
		return true
	}
	_ = json.NewEncoder(w).Encode(forkRunsPage{TotalCount: search.total, Runs: append([]forkRun{}, listed...)})
	return true
}

func (g *forkRunsGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !g.answer(w, r) {
		g.t.Errorf("the server was asked for %s, which no run read asks for", r.URL.Path)
		http.NotFound(w, r)
	}
}

func (g *forkRunsGitHub) taken() []forkRunsSearch {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.searches)
}

// forkRunsClientOf starts g on a loopback address of this test's own and answers a client of the
// head's run search against it.
func forkRunsClientOf(t *testing.T, g *forkRunsGitHub) forkRunsClient {
	t.Helper()
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(g)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	repo, err := ghrepo.Parse("the test's repository", "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	return forkRunsClient{http: server.Client(), base: server.URL, repo: repo, head: forkRunsTestHead}
}

// forkRunsServe answers the read of the head against g, with the clock now and the deadline
// until.
func forkRunsServe(t *testing.T, g *forkRunsGitHub, now func() time.Time, until time.Time) forkRunsResult {
	t.Helper()
	read := forkRunsRead{client: forkRunsClientOf(t, g), now: now, until: until}
	result, err := read.run(context.Background())
	if err != nil {
		t.Fatalf("the read failed: %v", err)
	}
	return result
}

// forkRunsListed holds result to listing exactly want's runs, each once.
func forkRunsListed(t *testing.T, result forkRunsResult, want []forkRun) {
	t.Helper()
	seen := map[int64]int{}
	for _, run := range result.Runs {
		seen[run.ID]++
	}
	for id, count := range seen {
		if count != 1 {
			t.Errorf("run %d is listed %d times", id, count)
		}
	}
	if len(result.Runs) != len(want) {
		t.Errorf("the read listed %d runs, want %d", len(result.Runs), len(want))
	}
	for _, run := range want {
		if seen[run.ID] != 1 {
			t.Errorf("run %d, created %s, is not listed", run.ID, run.CreatedAt)
			return
		}
	}
}

// RE1: a head with 250 runs is read in 3 pages of its own search, with no created slice, and its
// result is complete.
func TestForkRunsReadsEveryPageOfAHeadUnderTheCeiling(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 250 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*14*time.Second))
	}
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
	result := forkRunsServe(t, g, time.Now, time.Time{})
	if result.Result != forkRunsComplete || len(result.Incomplete) != 0 || result.Requests != 3 {
		t.Errorf("the read = %s, incomplete %v, %d requests; want complete in 3", result.Result, result.Incomplete, result.Requests)
	}
	var pages []int
	for _, search := range g.taken() {
		if search.created != "" {
			t.Errorf("the read asked for the created slice %s of a search under the ceiling", search.created)
		}
		pages = append(pages, search.page)
	}
	if !slices.Equal(pages, []int{1, 2, 3}) {
		t.Errorf("the read asked for pages %v, want 1, 2 and 3", pages)
	}
	forkRunsListed(t, result, g.runs)
}

// RE2: a head with 2,600 runs over a day, past the ceiling, is split by created time, each slice
// at the ceiling halved into two that meet with no gap and no overlap, and every run is listed
// once: the runs its own first page listed again in the slices are listed once, and so are the
// two runs on each side of the first halving's boundary. Its result is complete.
func TestForkRunsSplitsASearchPastTheCeilingByCreatedTime(t *testing.T) {
	t.Parallel()
	// The first halving of [forkRunsFloor, newest] ends its first half at mid.
	mid := forkRunsFloor + (forkRunsNewest.Unix()-forkRunsFloor)/2
	times := []time.Time{time.Unix(mid, 0), time.Unix(mid+1, 0)}
	for i := range 2598 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*33*time.Second))
	}
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
	result := forkRunsServe(t, g, time.Now, time.Time{})
	if result.Result != forkRunsComplete || len(result.Incomplete) != 0 {
		t.Errorf("the read = %s, incomplete %v; want complete", result.Result, result.Incomplete)
	}
	forkRunsListed(t, result, g.runs)
	searches := g.taken()
	if result.Requests != len(searches) {
		t.Errorf("the read counts %d requests, and the server answered %d", result.Requests, len(searches))
	}
	answered, firsts := 0, map[string]forkRunsSearch{}
	for _, search := range searches {
		answered += len(search.listed)
		if search.page == 1 {
			firsts[search.created] = search
		}
	}
	if answered <= len(g.runs) {
		t.Errorf("the server listed %d runs in all, so no run came twice to remove", answered)
	}
	if first, ok := firsts[""]; !ok || first.total != len(g.runs) {
		t.Fatalf("the read did not start with the head's own search")
	}
	var leaves []forkRunsSearch
	for created, search := range firsts {
		if created == "" {
			continue
		}
		if search.total < forkRunsCeiling {
			leaves = append(leaves, search)
			continue
		}
		half := search.since.Unix() + (search.before.Unix()-search.since.Unix())/2
		for _, slice := range []forkRunsSlice{{search.since.Unix(), half}, {half + 1, search.before.Unix()}} {
			if _, ok := firsts[forkRunsSecond(slice.from)+".."+forkRunsSecond(slice.to)]; !ok {
				t.Errorf("the slice %s returned %d and its half %s..%s was not read", created, search.total, forkRunsSecond(slice.from), forkRunsSecond(slice.to))
			}
		}
	}
	slices.SortFunc(leaves, func(a, b forkRunsSearch) int { return a.since.Compare(b.since) })
	next := forkRunsFloor
	for _, leaf := range leaves {
		if leaf.since.Unix() != next {
			t.Errorf("the slice %s starts at %s, and the slices before it end before %s", leaf.created, leaf.since, time.Unix(next, 0).UTC())
		}
		next = leaf.before.Unix() + 1
	}
	if next != forkRunsNewest.Unix()+1 {
		t.Errorf("the slices under the ceiling end at %s, want the newest run's %s", time.Unix(next-1, 0).UTC(), forkRunsNewest)
	}
}

// RE3: a head with 1,200 runs created in one second has the result ceiling: the one-second slice
// still returns the ceiling and stays incomplete, and the 1,000 runs GitHub lists of it are
// listed.
func TestForkRunsReportsAOneSecondSliceAtTheCeiling(t *testing.T) {
	t.Parallel()
	times := make([]time.Time, 1200)
	for i := range times {
		times[i] = forkRunsNewest
	}
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
	result := forkRunsServe(t, g, time.Now, time.Time{})
	want := []forkRunsSlice{{forkRunsNewest.Unix(), forkRunsNewest.Unix()}}
	if result.Result != forkRunsCeilingResult || !slices.Equal(result.Incomplete, want) {
		t.Errorf("the read = %s, incomplete %v; want ceiling with the one second %s alone", result.Result, result.Incomplete, forkRunsNewest)
	}
	forkRunsListed(t, result, g.runs[:forkRunsCeiling])
	if data, err := json.Marshal(result.Incomplete); err != nil || string(data) != `[{"from":"2026-12-07T12:00:00Z","to":"2026-12-07T12:00:00Z"}]` {
		t.Errorf("the slice left is %s (%v)", data, err)
	}
}

// forkRunsClock is a read's clock that moves one second at each reading, from start, and the
// reading the server records each answer at (forkRunsGitHub.at).
func forkRunsClock(start time.Time) (now, last func() time.Time) {
	var mu sync.Mutex
	readings := 0
	now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		readings++
		return start.Add(time.Duration(readings-1) * time.Second)
	}
	last = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return start.Add(time.Duration(max(readings-1, 0)) * time.Second)
	}
	return now, last
}

// forkRunsBefore fails where the server answered a request whose clock reading was at or after
// until.
func forkRunsBefore(t *testing.T, g *forkRunsGitHub, until time.Time) {
	t.Helper()
	for _, search := range g.taken() {
		if !search.at.Before(until) {
			t.Errorf("the read sent page %d of %q at %s, at or after its deadline %s", search.page, search.created, search.at, until)
		}
	}
}

// RE4: a deadline that passes while slices remain stops the read before its next request: its
// result is time, no request goes at or after the deadline, the slices left are its incomplete
// ones, and every run it did not list was created within one of them. The clock is the read's
// own, one second a reading.
func TestForkRunsStopsAtItsDeadlineWithTheSlicesLeft(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 2600 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*33*time.Second))
	}
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	clock, last := forkRunsClock(start)
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), at: last}
	until := start.Add(5 * time.Second)
	result := forkRunsServe(t, g, clock, until)
	if result.Result != forkRunsTime || len(result.Incomplete) == 0 || result.Requests != 4 || len(g.taken()) != 4 {
		t.Fatalf("the read = %s, incomplete %v, %d requests; want time, stopped with slices left after 4", result.Result, result.Incomplete, result.Requests)
	}
	forkRunsBefore(t, g, until)
	listed := map[int64]bool{}
	for _, run := range result.Runs {
		listed[run.ID] = true
	}
	for _, run := range g.runs {
		created, _ := time.Parse(time.RFC3339, run.CreatedAt)
		if listed[run.ID] {
			continue
		}
		if !slices.ContainsFunc(result.Incomplete, func(s forkRunsSlice) bool { return s.from <= created.Unix() && created.Unix() <= s.to }) {
			t.Errorf("run %d, created %s, is neither listed nor in a slice left", run.ID, run.CreatedAt)
			return
		}
	}
}

// RE6: --until bounds the head search's own pages too. A first search of 3 pages whose deadline
// comes after page 1 sends no page 2 or 3: its result is time, with the whole range left. A
// deadline already past reads nothing, in the read and in the command itself: no request, result
// time.
func TestForkRunsSendsNoPageOfItsFirstSearchAfterItsDeadline(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 250 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*14*time.Second))
	}
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	whole := []forkRunsSlice{{forkRunsFloor, start.Unix()}}
	t.Run("after page 1", func(t *testing.T) {
		t.Parallel()
		clock, last := forkRunsClock(start)
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), at: last}
		// The clock reads start for the range, start+1s before page 1 and start+2s before page 2.
		until := start.Add(2 * time.Second)
		result := forkRunsServe(t, g, clock, until)
		var pages []int
		for _, search := range g.taken() {
			pages = append(pages, search.page)
		}
		if result.Result != forkRunsTime || result.Requests != 1 || !slices.Equal(pages, []int{1}) || !slices.Equal(result.Incomplete, whole) {
			t.Errorf("the read = %s, %d requests, pages %v, incomplete %v; want time after page 1 alone, the whole range left", result.Result, result.Requests, pages, result.Incomplete)
		}
		if len(result.Runs) != forkRunsPerPage {
			t.Errorf("the read listed %d runs, want page 1's %d", len(result.Runs), forkRunsPerPage)
		}
		forkRunsBefore(t, g, until)
	})
	t.Run("a deadline already past", func(t *testing.T) {
		t.Parallel()
		clock, last := forkRunsClock(start)
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), at: last}
		result := forkRunsServe(t, g, clock, start.Add(-time.Second))
		if result.Result != forkRunsTime || result.Requests != 0 || len(g.taken()) != 0 || len(result.Runs) != 0 || !slices.Equal(result.Incomplete, whole) {
			t.Errorf("the read = %s, %d requests (the server answered %d), %d runs, incomplete %v; want time, nothing read and the whole range left", result.Result, result.Requests, len(g.taken()), len(result.Runs), result.Incomplete)
		}
	})
	t.Run("the command with a deadline already past", func(t *testing.T) {
		t.Parallel()
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
		env, proxy := forkRunsRig(t, g)
		ghJournalOpenUnit(t, env, "fork-runs-past")
		env[ghJournalUnitVar] = "fork-runs-past"
		code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead,
			"--until", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
		if result := forkRunsOutput(t, code, stdout, stderr); result.Result != forkRunsTime || result.Requests != 0 || len(result.Runs) != 0 || len(result.Incomplete) != 1 {
			t.Errorf("legion fork-runs past its deadline = %s, %d requests, %d runs, %d slices left; want time and nothing read", result.Result, result.Requests, len(result.Runs), len(result.Incomplete))
		}
		if sent := proxy.relayTake(); len(sent) != 0 || len(g.taken()) != 0 {
			t.Errorf("the command past its deadline sent %d requests", len(sent))
		}
		if shape := ghJournalShape(ghJournalRead(t, env, "fork-runs-past")); !slices.Equal(shape, []string{"unit_open"}) {
			t.Errorf("the journal holds %q, want the registration alone", shape)
		}
	})
}

// ceilingRead says whether the server answered the last page of a one-second slice at the
// ceiling.
func (g *forkRunsGitHub) ceilingRead() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.ContainsFunc(g.searches, func(s forkRunsSearch) bool {
		return s.created != "" && s.since.Equal(s.before) && s.total >= forkRunsCeiling && s.page == forkRunsCeiling/forkRunsPerPage
	})
}

// Where a one-second slice still at the ceiling and the deadline both come, the result is time
// only where the deadline stopped a request the read still had to make: a ceiling slice read
// before a deadline that leaves newer slices unread is time, and one whose reading is the read's
// last, a deadline coming after it, is ceiling. The deadline here passes the moment the ceiling
// slice's last page is answered.
func TestForkRunsAnswersTimeOnlyWhereTheDeadlineStoppedARequestStillToMake(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	clock := func(g *forkRunsGitHub) func() time.Time {
		return func() time.Time {
			if g.ceilingRead() {
				return until
			}
			return until.Add(-time.Hour)
		}
	}
	t.Run("slices left", func(t *testing.T) {
		t.Parallel()
		old := forkRunsNewest.Add(-72 * time.Hour)
		var times []time.Time
		for range 1200 {
			times = append(times, old)
		}
		for i := range 1500 {
			times = append(times, forkRunsNewest.Add(-time.Duration(i)*50*time.Second))
		}
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
		result := forkRunsServe(t, g, clock(g), until)
		ceilingSlice := forkRunsSlice{old.Unix(), old.Unix()}
		if result.Result != forkRunsTime || !slices.Contains(result.Incomplete, ceilingSlice) || len(result.Incomplete) < 2 {
			t.Errorf("the read = %s, incomplete %v; want time, with the ceiling slice and the slices the deadline left", result.Result, result.Incomplete)
		}
	})
	t.Run("the ceiling slice last", func(t *testing.T) {
		t.Parallel()
		times := make([]time.Time, 1200)
		for i := range times {
			times[i] = forkRunsNewest
		}
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
		result := forkRunsServe(t, g, clock(g), until)
		if want := []forkRunsSlice{{forkRunsNewest.Unix(), forkRunsNewest.Unix()}}; result.Result != forkRunsCeilingResult || !slices.Equal(result.Incomplete, want) {
			t.Errorf("the read = %s, incomplete %v; want ceiling, the deadline having stopped nothing", result.Result, result.Incomplete)
		}
	})
}

// A page that lists no run before the last page its search's total_count implies leaves runs of
// that search unlisted: the read lists the search's slice incomplete, the whole range for the
// head's own search, and answers time, never complete, since a later read can list them; a created
// slice left so does not stop the read, which goes on to the slices after it.
func TestForkRunsLeavesASliceIncompleteWhereAPageComesBackEmpty(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	clock := func() time.Time { return start }
	t.Run("the head's own search", func(t *testing.T) {
		t.Parallel()
		var times []time.Time
		for i := range 250 {
			times = append(times, forkRunsNewest.Add(-time.Duration(i)*14*time.Second))
		}
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), emptied: func(_ string, page int) bool { return page == 2 }}
		result := forkRunsServe(t, g, clock, time.Time{})
		if whole := []forkRunsSlice{{forkRunsFloor, start.Unix()}}; result.Result != forkRunsTime || result.Requests != 2 || !slices.Equal(result.Incomplete, whole) {
			t.Errorf("the read = %s, %d requests, incomplete %v; want time after page 2 of 3 came back empty, the whole range left", result.Result, result.Requests, result.Incomplete)
		}
		forkRunsListed(t, result, g.runs[:forkRunsPerPage])
	})
	t.Run("a created slice", func(t *testing.T) {
		t.Parallel()
		// The first halving of [forkRunsFloor, newest] ends its older half at mid: 600 runs in the
		// hour before mid, and 600 in the last ten hours.
		mid := forkRunsFloor + (forkRunsNewest.Unix()-forkRunsFloor)/2
		var times []time.Time
		for i := range 600 {
			times = append(times, time.Unix(mid-3600+int64(i), 0), forkRunsNewest.Add(-time.Duration(i)*time.Minute))
		}
		older := forkRunsSlice{forkRunsFloor, mid}
		g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), emptied: func(created string, page int) bool {
			return created == forkRunsSecond(older.from)+".."+forkRunsSecond(older.to) && page == 2
		}}
		result := forkRunsServe(t, g, clock, time.Time{})
		if result.Result != forkRunsTime || !slices.Equal(result.Incomplete, []forkRunsSlice{older}) {
			t.Errorf("the read = %s, incomplete %v; want time, with the older half %v alone left", result.Result, result.Incomplete, older)
		}
		var newer, olderRuns []forkRun
		for _, run := range g.runs {
			if created, _ := time.Parse(time.RFC3339, run.CreatedAt); created.Unix() > mid {
				newer = append(newer, run)
			} else {
				olderRuns = append(olderRuns, run)
			}
		}
		forkRunsListed(t, result, append(newer, olderRuns[:forkRunsPerPage]...))
	})
}

// A 200 whose answer holds no total_count or no workflow_runs list, absent or null, says nothing
// of the runs the search holds: the read refuses it, with an error naming the endpoint and the
// field. An answer with both, a count of 0 and an empty list, is a head with no run.
func TestForkRunsRefusesAnAnswerWithNoCountOrNoList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ body, missing string }{
		{`{"workflow_runs":[]}`, "total_count"},
		{`{"total_count":null,"workflow_runs":[]}`, "total_count"},
		{`{"total_count":0}`, "workflow_runs"},
		{`{"total_count":0,"workflow_runs":null}`, "workflow_runs"},
		{`{"total_count":0,"workflow_runs":[]}`, ""},
	} {
		read := forkRunsRead{client: forkRunsClientOf(t, &forkRunsGitHub{t: t, raw: tc.body}), now: time.Now}
		result, err := read.run(context.Background())
		switch {
		case tc.missing == "" && (err != nil || result.Result != forkRunsComplete || len(result.Runs) != 0):
			t.Errorf("the answer %s reads as %s with %d runs (%v); want complete with no run", tc.body, result.Result, len(result.Runs), err)
		case tc.missing != "" && (err == nil || !strings.Contains(err.Error(), "GET /repos/acme/widgets/actions/runs") || !strings.Contains(err.Error(), tc.missing)):
			t.Errorf("the answer %s reads as %s (%v); want a refusal naming the endpoint and %s", tc.body, result.Result, err, tc.missing)
		}
	}
}

// forkRunsRig is the environment of a `legion fork-runs` run as the controller makes it, through
// ghRelayRig's capture proxy, which answers the head's run searches from g.
func forkRunsRig(t *testing.T, g *forkRunsGitHub) (map[string]string, *captureProxy) {
	t.Helper()
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_SESSION_REST_BUDGET"] = "100000"
	proxy.relayHandler(g.answer)
	return env, proxy
}

// forkRunsPrinted is the object `legion fork-runs` printed, as its reader reads it.
type forkRunsPrinted struct {
	Repository string              `json:"repository"`
	HeadSHA    string              `json:"head_sha"`
	Result     string              `json:"result"`
	Requests   int                 `json:"requests"`
	Runs       []forkRun           `json:"runs"`
	Incomplete []map[string]string `json:"incomplete"`
}

// forkRunsOutput is the one JSON object a run printed, each of its keys present and none other.
func forkRunsOutput(t *testing.T, code int, stdout, stderr string) forkRunsPrinted {
	t.Helper()
	var shape map[string]json.RawMessage
	var printed forkRunsPrinted
	if code != 0 || json.Unmarshal([]byte(stdout), &shape) != nil || json.Unmarshal([]byte(stdout), &printed) != nil {
		t.Fatalf("legion fork-runs = exit %d, stdout %.300q, stderr %q; want exit 0 and one JSON object", code, stdout, stderr)
	}
	keys := slices.Sorted(maps.Keys(shape))
	if want := []string{"head_sha", "incomplete", "repository", "requests", "result", "runs"}; !slices.Equal(keys, want) {
		t.Errorf("the output's keys are %q, want %q", keys, want)
	}
	if printed.Repository != "acme/widgets" || printed.HeadSHA != forkRunsTestHead || printed.Runs == nil || printed.Incomplete == nil {
		t.Errorf("the output names %q at %q, runs %v and incomplete %v; want acme/widgets, the head and two arrays", printed.Repository, printed.HeadSHA, printed.Runs == nil, printed.Incomplete == nil)
	}
	if !slices.Contains([]string{forkRunsComplete, forkRunsTime, forkRunsCeilingResult}, printed.Result) || (printed.Result == forkRunsComplete) != (len(printed.Incomplete) == 0) {
		t.Errorf("the output's result is %q with %d slices left; want complete, time or ceiling, and slices left exactly when not complete", printed.Result, len(printed.Incomplete))
	}
	for _, slice := range printed.Incomplete {
		_, fromErr := time.Parse(time.RFC3339, slice["from"])
		_, toErr := time.Parse(time.RFC3339, slice["to"])
		if fromErr != nil || toErr != nil || len(slice) != 2 {
			t.Errorf("the slice left %v is no {from, to} of RFC 3339 times", slice)
		}
	}
	return printed
}

// Every request of `legion fork-runs` goes through the `legion gh` relay: under
// LEGION_GH_JOURNAL_UNIT it is journaled as `legion gh api`'s are, a start and a response for each
// page, and it carries the routed gh directory's token.
func TestForkRunsJournalsEachRequestInTheUnit(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 150 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*time.Minute))
	}
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...)}
	env, proxy := forkRunsRig(t, g)
	ghJournalOpenUnit(t, env, "fork-runs-1")
	env[ghJournalUnitVar] = "fork-runs-1"
	code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead)
	result := forkRunsOutput(t, code, stdout, stderr)
	if result.Result != forkRunsComplete || result.Requests != 2 || len(result.Runs) != 150 {
		t.Errorf("the read = %s, %d requests, %d runs; want complete, 2 requests and 150 runs", result.Result, result.Requests, len(result.Runs))
	}
	sent := proxy.relayTake()
	if len(sent) != 2 {
		t.Fatalf("the proxy saw %d requests, want the 2 pages", len(sent))
	}
	for _, request := range sent {
		if request.auth != "token "+ghJournalToken("acme_write") {
			t.Errorf("the request %s carried another credential than the routed directory's token", request.uri)
		}
	}
	records := ghJournalRead(t, env, "fork-runs-1")
	if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1", "request_start 2", "response 2"}) {
		t.Fatalf("the journal holds %q, want a start and a response for each page", shape)
	}
	for i := range 2 {
		ghJournalCheckPair(t, "fork-runs-1", records[1+2*i], records[2+2*i], i+1, "gh", "GET", "/repos/acme/widgets/actions/runs?head_sha&page&per_page")
		if records[2+2*i]["status"] != "200" {
			t.Errorf("page %d's response is %v", i+1, records[2+2*i]["status"])
		}
	}
}

// RE5: the command itself, `legion fork-runs --until <2 seconds ahead>`, against a server whose
// every slice keeps the ceiling, prints the result time with the slices left, and ends no later
// than the deadline plus its longest request. It reads the deadline before each request, so
// every request but its last reached the relay before the deadline, and the last one less than
// one request's time after it (the relay journals a start as it sends it upstream, a moment after
// the command's own reading of the clock).
func TestForkRunsReturnsByItsDeadlineWhenEverySliceKeepsTheCeiling(t *testing.T) {
	t.Parallel()
	g := &forkRunsGitHub{t: t, ceiling: true}
	env, _ := forkRunsRig(t, g)
	ghJournalOpenUnit(t, env, "fork-runs-deadline")
	env[ghJournalUnitVar] = "fork-runs-deadline"
	until := time.Now().Add(2 * time.Second)
	code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead,
		"--until", until.UTC().Format(time.RFC3339Nano))
	ended := time.Now()
	result := forkRunsOutput(t, code, stdout, stderr)
	if result.Result != forkRunsTime || len(result.Incomplete) == 0 || result.Requests < 2 {
		t.Fatalf("the read = %s, %d slices left, %d requests; want time, with slices left", result.Result, len(result.Incomplete), result.Requests)
	}
	var longest time.Duration
	var starts []time.Time
	for _, record := range ghJournalRead(t, env, "fork-runs-deadline") {
		switch record["kind"] {
		case "request_start":
			starts = append(starts, ghJournalParseTime(t, record["request_started_at"]))
		case "response":
			if took := ghJournalParseTime(t, record["response_at"]).Sub(ghJournalParseTime(t, record["request_started_at"])); took > longest {
				longest = took
			}
		}
	}
	if len(starts) != result.Requests {
		t.Fatalf("the journal holds %d starts, and the output counts %d requests", len(starts), result.Requests)
	}
	for i, started := range starts[:len(starts)-1] {
		if !started.Before(until) {
			t.Errorf("request %d of %d started at %s, at or after the deadline %s", i+1, len(starts), started, until)
		}
	}
	if last := starts[len(starts)-1]; last.Sub(until) > longest {
		t.Errorf("the last request started %s after the deadline, more than the longest request's %s", last.Sub(until), longest)
	}
	// What the command does after its last answer: print the object, close the relay, write its
	// call's line and exit.
	const exiting = time.Second
	if late := ended.Sub(until); late > longest+exiting {
		t.Errorf("the command ended %s after its deadline, past its longest request (%s) and %s to exit", late, longest, exiting)
	}
	if len(g.taken()) != result.Requests {
		t.Errorf("the server answered %d searches, and the output counts %d", len(g.taken()), result.Requests)
	}
}

// A build with no e2e_forkruns_stub tag reads nothing from LEGION_FORK_RUNS_STUB_URL: the read goes
// to GitHub through the relay, and the stub that variable names gets no request.
func TestForkRunsIgnoresTheStubVariableInADefaultBuild(t *testing.T) {
	t.Parallel()
	if forkRunsStub != nil {
		t.Skip("this build is tagged e2e_forkruns_stub, whose fork-runs reads the stub")
	}
	stub := &forkRunsGitHub{t: t, runs: forkRunsAt(forkRunsNewest)}
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(stub)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(forkRunsNewest, forkRunsNewest.Add(-time.Minute))}
	env, _ := forkRunsRig(t, g)
	env["LEGION_FORK_RUNS_STUB_URL"] = server.URL
	code, stdout, stderr := legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead)
	if result := forkRunsOutput(t, code, stdout, stderr); result.Result != forkRunsComplete || len(result.Runs) != 2 {
		t.Errorf("the read = %s, %d runs; want GitHub's 2, complete", result.Result, len(result.Runs))
	}
	if searches := stub.taken(); len(searches) != 0 {
		t.Errorf("the stub got %d requests in a default build", len(searches))
	}
	if searches := g.taken(); len(searches) != 1 {
		t.Errorf("GitHub got %d requests, want the one page", len(searches))
	}
}

// A malformed flag is refused with exit 2 before any request.
func TestForkRunsRefusesAMalformedFlag(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--repo", "acme", "--head", forkRunsTestHead},
		{"--repo", "acme/widgets", "--head", "4d61115"},
		{"--repo", "acme/widgets", "--head", strings.ToUpper(forkRunsTestHead)},
		{"--repo", "acme/widgets", "--head", forkRunsTestHead, "--until", "tomorrow"},
		{"--repo", "acme/widgets", "--head", forkRunsTestHead, "extra"},
	} {
		code, stdout, stderr := legionIn(t, t.TempDir(), map[string]string{}, "", append([]string{"fork-runs"}, args...)...)
		if code != 2 || stdout != "" || stderr == "" {
			t.Errorf("legion fork-runs %q = exit %d, stdout %q, stderr %q; want exit 2 and the refusal", args, code, stdout, stderr)
		}
	}
}
