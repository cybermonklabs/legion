package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Run enumeration rows RE1 to RE11 use forkRunsGitHub, which answers a run search as GitHub's REST
// reference describes: at most 1,000 results a search and pages past them empty. Each test's
// comment names its row; counted, emptied and raw simulate incomplete search answers.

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
// unchanged, as GitHub answers a page whose runs it no longer lists. counted, where set, is the
// total_count of every answer, in place of the runs the search holds: a search that counts more
// runs than it lists. straddle, where set, holds runs it lists, and counts, in each created slice
// that holds their creation or the second after it, so two slices that meet at that second both
// list them (RE10). raw, where set, is the body of every answer, status 200, in place of the
// page's run list.
type forkRunsGitHub struct {
	t        *testing.T
	runs     []forkRun
	ceiling  bool
	at       func() time.Time
	emptied  func(created string, page int) bool
	counted  int
	straddle map[int64]bool
	raw      string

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
		within := func(at time.Time) bool { return !at.Before(since) && !at.After(before) }
		matching = slices.DeleteFunc(slices.Clone(g.runs), func(run forkRun) bool {
			created, _ := time.Parse(time.RFC3339, run.CreatedAt)
			return !within(created) && !(g.straddle[run.ID] && within(created.Add(time.Second)))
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
		if g.counted > 0 {
			search.total = g.counted
		}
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

// RE7: a search whose total_count is 100 and whose one page lists one run listed fewer runs than
// it counted: the read keeps the one run, answers time, and leaves the search's slice, the whole
// range for the head's own search, incomplete.
func TestForkRunsLeavesASearchIncompleteThatListsFewerRunsThanItCounts(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(forkRunsNewest), counted: 100}
	result := forkRunsServe(t, g, func() time.Time { return start }, time.Time{})
	if whole := []forkRunsSlice{{forkRunsFloor, start.Unix()}}; result.Result != forkRunsTime || result.Requests != 1 || !slices.Equal(result.Incomplete, whole) {
		t.Errorf("the read = %s, %d requests, incomplete %v; want time after its one page, the whole range left", result.Result, result.Requests, result.Incomplete)
	}
	forkRunsListed(t, result, g.runs)
}

// RE8: a search whose total_count is 250 and whose three pages list 100, 100 and 1 run, a last
// page with fewer runs than its place needs and none of them empty, listed fewer runs than it
// counted: the read reads the three pages, keeps the 201 runs, answers time and leaves the whole
// range incomplete.
func TestForkRunsLeavesASearchIncompleteWhoseLastPageIsShort(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range 201 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*14*time.Second))
	}
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(times...), counted: 250}
	result := forkRunsServe(t, g, func() time.Time { return start }, time.Time{})
	if whole := []forkRunsSlice{{forkRunsFloor, start.Unix()}}; result.Result != forkRunsTime || result.Requests != 3 || !slices.Equal(result.Incomplete, whole) {
		t.Errorf("the read = %s, %d requests, incomplete %v; want time after its 3 pages, the whole range left", result.Result, result.Requests, result.Incomplete)
	}
	forkRunsListed(t, result, g.runs)
}

// RE9: a search whose total_count is 200 and whose two pages list the same 100 runs listed 100
// distinct runs of the 200 it counted: the read keeps the 100 runs, each once, answers time and
// leaves the whole range incomplete.
func TestForkRunsLeavesASearchIncompleteWhosePagesRepeatRuns(t *testing.T) {
	t.Parallel()
	var times []time.Time
	for i := range forkRunsPerPage {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*14*time.Second))
	}
	runs := forkRunsAt(times...)
	body, err := json.Marshal(forkRunsPage{TotalCount: 200, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.December, 7, 13, 0, 0, 0, time.UTC)
	g := &forkRunsGitHub{t: t, raw: string(body)}
	result := forkRunsServe(t, g, func() time.Time { return start }, time.Time{})
	if whole := []forkRunsSlice{{forkRunsFloor, start.Unix()}}; result.Result != forkRunsTime || result.Requests != 2 || !slices.Equal(result.Incomplete, whole) {
		t.Errorf("the read = %s, %d requests, incomplete %v; want time after its 2 pages, the whole range left", result.Result, result.Requests, result.Incomplete)
	}
	forkRunsListed(t, result, runs)
}

// RE10: a head's search of 1,000, split into created slices each full and consistent, two runs
// listed in the two slices of the first halving, is complete, and lists every run once: a slice
// counts the runs its own pages list, those another slice or the head's own search listed too
// included.
func TestForkRunsCountsTheRunsItsSlicesShareInEachSlice(t *testing.T) {
	t.Parallel()
	// The first halving of [forkRunsFloor, newest] ends its older half at mid: the two shared runs
	// are created at mid, and listed in the older half and in the newer one, which holds mid+1.
	mid := forkRunsFloor + (forkRunsNewest.Unix()-forkRunsFloor)/2
	times := []time.Time{time.Unix(mid, 0), time.Unix(mid, 0)}
	for i := range 400 {
		times = append(times, time.Unix(mid-1-int64(i), 0))
	}
	for i := range 598 {
		times = append(times, forkRunsNewest.Add(-time.Duration(i)*time.Minute))
	}
	runs := forkRunsAt(times...)
	shared := map[int64]bool{9_000_000_000: true, 9_000_000_001: true}
	g := &forkRunsGitHub{t: t, runs: runs, straddle: shared}
	result := forkRunsServe(t, g, time.Now, time.Time{})
	if result.Result != forkRunsComplete || len(result.Incomplete) != 0 {
		t.Errorf("the read = %s, incomplete %v; want complete", result.Result, result.Incomplete)
	}
	forkRunsListed(t, result, runs)
	listedIn := map[int64]map[string]bool{}
	for _, search := range g.taken() {
		if search.created == "" || search.total >= forkRunsCeiling {
			continue
		}
		for _, id := range search.listed {
			if shared[id] {
				if listedIn[id] == nil {
					listedIn[id] = map[string]bool{}
				}
				listedIn[id][search.created] = true
			}
		}
	}
	for id := range shared {
		if len(listedIn[id]) != 2 {
			t.Errorf("run %d was listed in the slices %v, want the two of the first halving", id, listedIn[id])
		}
	}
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

// RE5: the command itself reads until a deadline two seconds ahead, against searches that keep
// reaching the ceiling. It returns time with the slices left. Every journaled start and every
// server-observed request precedes --until. The last local page attempt may be canceled before
// journal admission or before reaching the server; every earlier answer's runs stay listed.
func TestForkRunsReturnsByItsDeadlineWhenEverySliceKeepsTheCeiling(t *testing.T) {
	t.Parallel()
	g := &forkRunsGitHub{t: t, ceiling: true, at: time.Now}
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
	if len(starts) < result.Requests-1 || len(starts) > result.Requests {
		t.Fatalf("the journal holds %d starts, and the output counts %d local attempts; want at most the last attempt not admitted", len(starts), result.Requests)
	}
	for i, started := range starts {
		if !started.Before(until) {
			t.Errorf("request %d of %d started at %s, at or after its deadline %s", i+1, len(starts), started, until)
		}
	}
	// Print the object, close the relay, write the call's line and exit.
	const exiting = time.Second
	if late := ended.Sub(until); late > longest+exiting {
		t.Errorf("the command ended %s after its deadline, past its longest request (%s) and %s to exit", late, longest, exiting)
	}
	searches := g.taken()
	if len(searches) < len(starts)-1 || len(searches) > len(starts) {
		t.Errorf("the server answered %d searches and the journal holds %d starts; want at most the last admitted attempt not sent", len(searches), len(starts))
	}
	forkRunsBefore(t, g, until)
	listed := map[int64]int{}
	for _, run := range result.Runs {
		listed[run.ID]++
		if listed[run.ID] != 1 {
			t.Errorf("run %d is listed more than once", run.ID)
		}
	}
	for _, search := range searches[:max(0, len(searches)-1)] {
		for _, id := range search.listed {
			if listed[id] != 1 {
				t.Errorf("run %d from an answered page was not retained", id)
			}
		}
	}
}

// RE11: the command itself, `legion fork-runs --until <3 seconds ahead>`, run while the test holds
// the unit's journal lock, makes no request: the relay's journal waits for the lock only as long
// as the request's context, which ends at --until, so the read answers time with the whole range
// left and one local page attempt counted, the journal holds no start, before or after --until,
// and the server sees no request. The command ends at its deadline, not the journal's lock bound.
func TestForkRunsSendsNothingWhoseJournalAdmissionOutlastsItsDeadline(t *testing.T) {
	t.Parallel()
	g := &forkRunsGitHub{t: t, runs: forkRunsAt(forkRunsNewest)}
	env, proxy := forkRunsRig(t, g)
	ghJournalOpenUnit(t, env, "fork-runs-admission")
	env[ghJournalUnitVar] = "fork-runs-admission"
	var code int
	var stdout, stderr string
	var until, ended time.Time
	if err := ghWithDirLock(context.Background(), filepath.Dir(ghJournalPath(env, "fork-runs-admission")), os.Getuid(), func() error {
		until = time.Now().Add(3 * time.Second)
		code, stdout, stderr = legionIn(t, t.TempDir(), env, "", "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead,
			"--until", until.UTC().Format(time.RFC3339Nano))
		ended = time.Now()
		return nil
	}); err != nil {
		t.Fatalf("the test could not hold the unit's lock: %v", err)
	}
	result := forkRunsOutput(t, code, stdout, stderr)
	if result.Result != forkRunsTime || result.Requests != 1 || len(result.Runs) != 0 || len(result.Incomplete) != 1 || result.Incomplete[0]["from"] != forkRunsSecond(forkRunsFloor) {
		t.Errorf("legion fork-runs = %s, %d local attempts, %d runs, slices left %v; want time, one attempt, nothing read and the whole range left", result.Result, result.Requests, len(result.Runs), result.Incomplete)
	}
	if sent := proxy.relayTake(); len(sent) != 0 || len(g.taken()) != 0 {
		t.Errorf("the server saw %d requests, want none", len(sent))
	}
	if shape := ghJournalShape(ghJournalRead(t, env, "fork-runs-admission")); !slices.Equal(shape, []string{"unit_open"}) {
		t.Errorf("the journal holds %q, want the registration alone", shape)
	}
	dir := filepath.Dir(ghJournalPath(env, "fork-runs-admission"))
	if seq := readRecord(t, filepath.Join(dir, ghJournalSeqFile)); seq != "0\n" {
		t.Errorf("expired admission consumed sequence %q, want zero", seq)
	}
	if lost := readRecord(t, filepath.Join(dir, ghJournalLost)); lost != "" {
		t.Errorf("expired admission fabricated unacknowledged observations: %q", lost)
	}
	// Allow process cleanup and scheduling, not another recorder lock wait.
	const allowance = time.Second
	if late := ended.Sub(until); late > allowance {
		t.Errorf("the command ended %s after its deadline; want at most %s for cleanup", late, allowance)
	}
}

// Hold child notification while the root records its cause, as cancellation propagation can
// do when the relay observes the root before the native HTTP client's child is notified.
type forkRunsHeldCancellation struct {
	context.Context
	done <-chan struct{}
}

func (c forkRunsHeldCancellation) Done() <-chan struct{} { return c.done }

func TestForkRunsUsesTheExplicitDeadlineCauseWithoutHidingRealErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, wantError string
		status                int
		cause                 error
		eof, until, complete  bool
	}{
		{name: "root cutoff before child notification", cause: errForkRunsUntil, eof: true, until: true},
		{name: "genuine EOF without a cutoff", eof: true, wantError: "EOF"},
		{name: "genuine EOF after the read clock passes until", eof: true, until: true, wantError: "EOF"},
		{name: "another cancellation cause", cause: errors.New("signal cancellation"), eof: true, until: true, wantError: "EOF"},
		{name: "request timeout is not until", cause: context.DeadlineExceeded, eof: true, until: true, wantError: "EOF"},
		{name: "upstream 502", status: http.StatusBadGateway, body: `{"message":"upstream unavailable"}`, until: true, wantError: "HTTP 502: upstream unavailable"},
		{name: "upstream 429", status: http.StatusTooManyRequests, body: `{"message":"rate limit"}`, until: true, wantError: "HTTP 429: rate limit"},
		{name: "malformed answer", status: http.StatusOK, body: "{", until: true, wantError: "the answer is no run list"},
		{name: "completed answer at cutoff", cause: errForkRunsUntil, until: true, status: http.StatusOK, body: `{"total_count":0,"workflow_runs":[]}`, complete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, pass, cancel := testwait.StandInDeadline(context.Background())
			defer cancel()
			notify := make(chan struct{})
			defer close(notify)
			parent := forkRunsHeldCancellation{Context: root, done: notify}
			var late atomic.Bool
			base := ghJournalServe(t, func(w http.ResponseWriter, _ *http.Request) {
				late.Store(true)
				if tc.cause != nil {
					pass(tc.cause)
				}
				if tc.eof {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			repo, err := ghrepo.Parse("the test's repository", "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			client := forkRunsClient{http: &http.Client{}, base: base, repo: repo, head: forkRunsTestHead}
			read := forkRunsRead{client: client, now: func() time.Time {
				if late.Load() {
					return forkRunsNewest.Add(2 * time.Hour)
				}
				return forkRunsNewest
			}}
			if tc.until {
				read.until = forkRunsNewest.Add(time.Hour)
			}
			result, err := read.run(parent)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || read.stopped {
					t.Fatalf("read = %+v, %v, stopped %t; want the real error %q", result, err, read.stopped, tc.wantError)
				}
			} else if tc.complete {
				if err != nil || result.Result != forkRunsComplete || result.Requests != 1 || len(result.Incomplete) != 0 {
					t.Fatalf("completed read = %+v, %v; cleanup at the cutoff must not make it incomplete", result, err)
				}
			} else if err != nil || result.Result != forkRunsTime || result.Requests != 1 || len(result.Incomplete) != 1 || len(result.Runs) != 0 {
				t.Fatalf("cutoff read = %+v, %v; want time, one local attempt and the whole range left", result, err)
			}
		})
	}
}

func TestForkRunsBoundsResponseRecordingAndCompletedCacheFinalizationByUntil(t *testing.T) {
	t.Parallel()
	for _, cacheStore := range []bool{false, true} {
		t.Run("cache-store="+strconv.FormatBool(cacheStore), func(t *testing.T) {
			t.Parallel()
			g := &forkRunsGitHub{t: t, runs: forkRunsAt(forkRunsNewest)}
			env, proxy := forkRunsRig(t, g)
			const unit = "fork-runs-answer-lock"
			ghJournalOpenUnit(t, env, unit)
			env[ghJournalUnitVar] = unit
			reached, release := make(chan struct{}, 1), make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			body, err := json.Marshal(forkRunsPage{TotalCount: 1, Runs: g.runs})
			if err != nil {
				t.Fatal(err)
			}
			proxy.relayHandler(func(w http.ResponseWriter, request *http.Request) bool {
				reached <- struct{}{}
				select {
				case <-release:
				case <-request.Context().Done():
					return true
				}
				if cacheStore {
					w.Header().Set("ETag", ghRelayETag)
					w.Header().Set("Content-Length", strconv.Itoa(len(body)+1))
				}
				return g.answer(w, request)
			})
			t.Cleanup(free)
			until := time.Now().Add(3 * time.Second)
			cmd := legionCommand(t, t.TempDir(), env, "fork-runs", "--repo", "acme/widgets", "--head", forkRunsTestHead,
				"--until", until.UTC().Format(time.RFC3339Nano))
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			var waited error
			go func() { waited = cmd.Wait(); close(ended) }()
			t.Cleanup(func() {
				free()
				select {
				case <-ended:
				default:
					_ = cmd.Process.Kill()
					<-ended
				}
			})
			testwait.Receive(t, "the admitted request to reach upstream", reached)
			lockDir := filepath.Dir(ghJournalPath(env, unit))
			if cacheStore {
				lockDir = filepath.Join(env["XDG_CACHE_HOME"], "legion-gh")
			}
			held := ghHoldRelayLock(t, lockDir)
			free()
			// One second covers teardown and scheduling, not the five- or ten-second lock wait.
			testwait.ReceiveWithin(t, time.Until(until)+time.Second, "fork-runs to exit at --until", "recorder or cache finalization waited past the explicit cutoff", ended)
			held.requireHeld(t)
			if waited != nil {
				t.Fatalf("fork-runs failed instead of printing its result: %v, stdout %q, stderr %q", waited, stdout.String(), stderr.String())
			}
			result := forkRunsOutput(t, 0, stdout.String(), stderr.String())
			records := ghJournalRead(t, env, unit)
			if result.Requests != 1 || len(g.taken()) != 1 || len(proxy.relayTake()) != 1 {
				t.Fatalf("read made more than its one admitted page attempt: %+v", result)
			}
			if cacheStore {
				if result.Result != forkRunsComplete || len(result.Runs) != 1 || result.Runs[0].ID != g.runs[0].ID || len(result.Incomplete) != 0 {
					t.Errorf("completed run data changed during cache finalization: %+v", result)
				}
				if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "response 1"}) {
					t.Errorf("the completed request's journal holds %q", shape)
				}
				entries, err := os.ReadDir(lockDir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if !strings.HasPrefix(entry.Name(), ".") {
						t.Errorf("expired cache finalization published %q", entry.Name())
					}
				}
			} else {
				if result.Result != forkRunsTime || len(result.Runs) != 0 || len(result.Incomplete) != 1 {
					t.Errorf("response recording past cutoff = %+v, want time and the whole range left", result)
				}
				if shape := ghJournalShape(records); !slices.Equal(shape, []string{"unit_open", "request_start 1", "collection_error 1"}) {
					t.Fatalf("the journal holds %q, want a visibly lost response", shape)
				}
				summary, _ := records[2]["summary"].(map[string]any)
				if summary["reason"] != "lock" || summary["failed_observation_id"] != unit+"/1/response" {
					t.Errorf("lost response accounting = %v", records[2])
				}
			}
			held.release()
			ghJournalClose(t, env, unit)
			responses := "0"
			var lost []string
			if cacheStore {
				responses = "1"
			} else {
				lost = []string{unit + "/1/response"}
			}
			ghJournalCheckSummary(t, ghJournalSummary(t, ghJournalRead(t, env, unit), unit), "1", responses, "1", lost...)
		})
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
