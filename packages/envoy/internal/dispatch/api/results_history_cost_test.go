package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type historyPull struct {
	number        int
	title, body   string
	baseRef, base string
	compareTotal  int
	// laterTotal, where it is not 0, is the total_commits the comparison's pages after page 1
	// count, and lastPageShift adds commits to its last page (above 0) or drops them (below 0).
	laterTotal, lastPageShift int
	commits                   []historyCommit
}

type historyCommit struct {
	sha, message string
}

func (p *historyPull) head() string { return p.commits[len(p.commits)-1].sha }

func longHistory(number int, head string, count int, message func(i int) string) *historyPull {
	pull := &historyPull{number: number, title: "Tidy the build", baseRef: "main", base: fmt.Sprintf("b5%02x%036x", number, 0)}
	for i := range count {
		sha := fmt.Sprintf("a%03x%036x", number, i)
		if i == count-1 {
			sha = head
		}
		pull.commits = append(pull.commits, historyCommit{sha: sha, message: message(i)})
	}
	return pull
}

func quietStep(int) string { return "A step of the work" }

func trailerAt(at int, issue string) func(i int) string {
	return func(i int) string {
		if i == at {
			return "Start the work\n\nDispatch: " + issue
		}
		return quietStep(i)
	}
}

func historyEntries(commits []historyCommit) []map[string]any {
	entries := make([]map[string]any, len(commits))
	for i, commit := range commits {
		entries[i] = map[string]any{"sha": commit.sha, "commit": map[string]any{"message": commit.message}}
	}
	return entries
}

func (p *historyPull) payload(counted bool) map[string]any {
	answer := map[string]any{
		"number": p.number, "title": p.title, "body": p.body,
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", parityRepo, p.number),
		"state":    "open", "merged": false, "updated_at": "2026-11-05T07:15:08Z",
		"head": map[string]any{"ref": "legion/x", "sha": p.head(), "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": p.baseRef, "sha": p.base, "repo": map[string]any{"full_name": parityRepo}},
	}
	if counted {
		answer["commits"] = len(p.commits)
	}
	return answer
}

const comparePerPage = 250

func (p *historyPull) comparison(page int) ([]byte, bool) {
	from, to := min((page-1)*comparePerPage, len(p.commits)), min(page*comparePerPage, len(p.commits))
	entries := historyEntries(p.commits[from:to])
	if to == len(p.commits) {
		for extra := range max(p.lastPageShift, 0) {
			entries = append(entries, historyEntries([]historyCommit{{sha: fmt.Sprintf("e%03x%036x", p.number, extra), message: "A step no count holds"}})...)
		}
		entries = entries[:max(len(entries)+min(p.lastPageShift, 0), 0)]
	}
	total := max(len(p.commits), p.compareTotal)
	if page > 1 && p.laterTotal != 0 {
		total = p.laterTotal
	}
	encoded, err := json.Marshal(map[string]any{"status": "ahead", "total_commits": total, "commits": entries})
	if err != nil {
		panic(err)
	}
	return encoded, to < len(p.commits)
}

type historyGitHub struct {
	mu       sync.Mutex
	pulls    map[int]*historyPull
	named    map[string][]int
	asked    map[string]int
	inFlight int
	peak     int
	held     map[int]bool
	release  chan struct{}
	arrived  chan int
	latency  time.Duration
}

func newHistoryGitHub() *historyGitHub {
	return &historyGitHub{
		pulls: map[int]*historyPull{}, named: map[string][]int{}, asked: map[string]int{},
		held: map[int]bool{}, release: make(chan struct{}), arrived: make(chan int, 64),
	}
}

func (g *historyGitHub) add(pulls ...*historyPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, pull := range pulls {
		g.pulls[pull.number] = pull
	}
}

func (g *historyGitHub) name(sha string, numbers ...int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.named[sha] = numbers
}

func (g *historyGitHub) slow(latency time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.latency = latency
}

func (g *historyGitHub) holdComparisons(numbers ...int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, number := range numbers {
		g.held[number] = true
	}
}

func (g *historyGitHub) letGo() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held = map[int]bool{}
	close(g.release)
	g.release = make(chan struct{})
}

func (g *historyGitHub) awaitHeld(t *testing.T, count int) []int {
	t.Helper()
	var arrived []int
	for range count {
		arrived = append(arrived, testwait.Receive(t, "a comparison to arrive at GitHub and be held", g.arrived))
	}
	return arrived
}

func historyRoute(route string, number int) string {
	return fmt.Sprintf("%s #%d", route, number)
}

func (g *historyGitHub) snapshot() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.asked)
}

func (g *historyGitHub) mostInFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

func (g *historyGitHub) wantPeak(t *testing.T, least, most int) {
	t.Helper()
	if peak := g.mostInFlight(); peak > most || peak < least {
		t.Errorf("at most %d of the read's calls were in flight at GitHub at once, want from %d to %d", peak, least, most)
	}
}

func (g *historyGitHub) serve(w http.ResponseWriter, r *http.Request, _ string) bool {
	if standInRepo(r) != parityRepo {
		return false
	}
	g.mu.Lock()
	var pull *historyPull
	var listed []*historyPull
	key := ""
	switch r.Pattern {
	case parityPulls:
		for _, number := range g.named[r.PathValue("sha")] {
			listed = append(listed, g.pulls[number])
		}
		key = pullsKey(parityRepo, r.PathValue("sha"))
	case parityPull, parityPullCommits:
		number, _ := strconv.Atoi(r.PathValue("number"))
		pull = g.pulls[number]
	case parityCompare:
		base, head := compareSides(r)
		for _, held := range g.pulls {
			if held.base == base && held.head() == head {
				pull = held
			}
		}
	}
	if pull == nil && listed == nil {
		g.mu.Unlock()
		return false
	}
	page := requestedPage(r)
	if pull != nil {
		key = historyRoute(r.Pattern, pull.number)
	}
	g.asked[key]++
	g.inFlight++
	g.peak = max(g.peak, g.inFlight)
	hold := pull != nil && r.Pattern == parityCompare && page == 1 && g.held[pull.number]
	release := g.release
	latency := g.latency
	var answer []byte
	next := false
	var err error
	switch {
	case listed != nil:
		payloads := make([]map[string]any, len(listed))
		for i, named := range listed {
			payloads[i] = named.payload(false)
		}
		answer, err = json.Marshal(payloads)
	case r.Pattern == parityPull:
		answer, err = json.Marshal(pull.payload(true))
	case r.Pattern == parityPullCommits:
		newest := pull.commits[max(0, len(pull.commits)-250):]
		from, to := min((page-1)*100, len(newest)), min(page*100, len(newest))
		next = to < len(newest)
		answer, err = json.Marshal(historyEntries(newest[from:to]))
	default:
		answer, next = pull.comparison(page)
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
	}()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	if hold {
		g.arrived <- pull.number
		select {
		case <-release:
		case <-r.Context().Done():
			return true
		}
	}
	if pull != nil && latency > 0 {
		if _, ended := testwait.Within(r.Context().Done(), latency); ended {
			return true
		}
	}
	if next {
		githubtest.LinkNextPage(w, r, page+1)
	}
	_, _ = w.Write(answer)
	return true
}

type historyRig struct {
	*discoveryRig
	histories *historyGitHub
	logged    *logBuffer
}

func newHistoryRig(t *testing.T, appKey, project string, configure func(*testServerOptions)) *historyRig {
	t.Helper()
	logged, logger := serverLog()
	rig := newDiscoveryRigWith(t, appKey, project, func(options *testServerOptions) {
		options.logger = logger
		if configure != nil {
			configure(options)
		}
	})
	histories := newHistoryGitHub()
	rig.github.holds(histories.serve)
	rig.upload(t, parityBeforeMergeCheck)
	return &historyRig{discoveryRig: rig, histories: histories, logged: logged}
}

func (r *historyRig) beside(t *testing.T) *historyRig {
	t.Helper()
	logged, logger := serverLog()
	stack := r.identity.stackWith(t, "the second Dispatch", parityWriterToken, func(options *testServerOptions) {
		options.store, options.logger = r.stack.rig.database, logger
	})
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	histories := newHistoryGitHub()
	github.holds(histories.serve)
	return &historyRig{
		discoveryRig: &discoveryRig{
			identity: r.identity, stack: stack, served: stack.rig.served, caller: r.caller, clock: r.clock,
			github: github, issue: r.issue, ids: r.ids, names: r.names,
		},
		histories: histories, logged: logged,
	}
}

var historyClockStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

const testHistoryDeadline = 30 * time.Second

func onTheClock(clock *clocktest.Fake, slots int) func(*testServerOptions) {
	return func(options *testServerOptions) {
		options.clock, options.resultsGitHubDeadline, options.resultsCallSlots = clock, testHistoryDeadline, slots
	}
}

type storedHistoryRow struct {
	head, base, issue, source string
	complete, marked, checked bool
	rule                      int
	keysHead                  *string
	trailers, mentions        []string
	decided                   *bool
}

func readStoredHistoryRow(t *testing.T, database *store.Store, number int) storedHistoryRow {
	t.Helper()
	var row storedHistoryRow
	if err := database.Pool.QueryRow(context.Background(), `
		select head_sha, base_ref, coalesce(issue_key, ''), attribution_source, attribution_complete,
			attribution_whole_read_at is not null, checked_at is not null, attribution_rule,
			attribution_commit_keys_head, attribution_commit_trailer_keys, attribution_commit_keys, attribution_history_decided
		from pull_request_heads where repo = $1 and number = $2
	`, parityRepo, number).Scan(&row.head, &row.base, &row.issue, &row.source, &row.complete, &row.marked, &row.checked,
		&row.rule, &row.keysHead, &row.trailers, &row.mentions, &row.decided); err != nil {
		t.Fatalf("read the head of %s#%d: %v", parityRepo, number, err)
	}
	return row
}

func (r storedHistoryRow) keysAt(head string) bool {
	return r.keysHead != nil && *r.keysHead == head && r.trailers != nil && r.mentions != nil
}

func (r storedHistoryRow) historyDecided() bool { return r.decided != nil && *r.decided }

func (r storedHistoryRow) String() string {
	keys := "no keys"
	if r.keysHead != nil {
		keys = fmt.Sprintf("keys %v and %v read at %.7s", r.trailers, r.mentions, *r.keysHead)
	}
	return fmt.Sprintf("at %.7s on %s credits %q by %s, complete %t, marked %t, read %t, rule %d, %s, decided by its history %t",
		r.head, r.base, r.issue, r.source, r.complete, r.marked, r.checked, r.rule, keys, r.historyDecided())
}

func reconcileUntil(t *testing.T, deps Deps, database *store.Store, what string, done func() (storedHistoryRow, bool)) {
	t.Helper()
	leases := storetest.Leases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		delivery.NewReconcile(database.Pool, deps.GitHub, deps.Events, deps.Attributor).FirstPassAtStart().Run(ctx, leases)
	}()
	testwait.Until(t, what, done)
	cancel()
	testwait.Receive(t, "the reconcile to stop", stopped)
}

var pastHeadBasis = fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)

func TestARecordedResultsReadThroughStoresNothingWithACappedHistory(t *testing.T) {
	t.Parallel()
	rig := newHistoryRig(t, fixtureAppPEM(t), "CAP", nil)
	rig.histories.add(
		longHistory(61, unheadedCommit, 300, trailerAt(10, rig.issue)),
		longHistory(62, unheadedCommit, 10_000, trailerAt(10, rig.issue)),
	)
	rig.histories.name(unheadedCommit, 61, 62)
	body := resultBody("k1", "pass", unheadedCommit, nil)
	delete(body, "role")
	response := recordResult(t, rig.stack.rig.handler, rig.issue, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("record k1's pass: status=%d body=%s", response.Code, response.Body.String())
	}
	asked := rig.histories.snapshot()
	if asked[historyRoute(parityCompare, 61)] == 0 || asked[historyRoute(parityPull, 62)] != 1 {
		t.Fatalf("want the whole comparison and one capped count, asked %v", asked)
	}
	wantCutReadThroughUnread(t, rig, "cap of 10000", 61, 62)
}

func TestACommitPullsRepairLeavesCutHistoryUnread(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name                      string
		count                     int
		compareTotal              int
		laterTotal, lastPageShift int
		wantCompare               int
		cause                     string
	}{
		{name: "GitHub count cap", count: 10_000, cause: "cap of 10000"},
		{name: "comparison page limit", count: 300, compareTotal: 10_001, wantCompare: 1, cause: "within 40 pages"},
		{name: "open pull request with inconsistent counts", count: 300, compareTotal: 301, wantCompare: 1, cause: "comparison counts another number"},
		{name: "a later comparison page that counts another total", count: 300, laterTotal: 301, wantCompare: 2, cause: "counts 301 commits on page 2, and counted 300 on page 1"},
		{name: "comparison pages that hold more commits than the total", count: 300, lastPageShift: 1, wantCompare: 2, cause: "lists 301 commits of the 300"},
		{name: "comparison pages that hold fewer commits than the total", count: 300, lastPageShift: -1, wantCompare: 2, cause: "ended with 299 of the 300"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			rig := newHistoryRig(t, fixtureAppPEM(t), "CUT", nil)
			pull := longHistory(62, unheadedCommit, scenario.count, trailerAt(10, rig.issue))
			pull.compareTotal, pull.laterTotal, pull.lastPageShift = scenario.compareTotal, scenario.laterTotal, scenario.lastPageShift
			rig.histories.add(pull)
			rig.histories.name(unheadedCommit, 62)

			fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
			const originalFailure = "the first read failed"
			pool := rig.stack.rig.database.Pool
			if err := delivery.StoreUnread(t.Context(), pool, fact, delivery.UnreadReadFailed, "the first read", errors.New(originalFailure)); err != nil {
				t.Fatal(err)
			}
			before := len(rig.stack.counter.Requests())
			err := rig.served.factReads().Resolve(t.Context(), fact)
			if err == nil || errors.Is(err, delivery.ErrFactRefused) || !strings.Contains(err.Error(), scenario.cause) {
				t.Errorf("repair answered %v, want a failed read naming %q", err, scenario.cause)
			}
			asked := rig.histories.snapshot()
			got := [4]int{asked[pullsKey(parityRepo, unheadedCommit)], asked[historyRoute(parityPullCommits, 62)],
				asked[historyRoute(parityPull, 62)], asked[historyRoute(parityCompare, 62)]}
			want := [4]int{1, 3, 1, scenario.wantCompare}
			if got != want {
				t.Errorf("repair's listing, list pages, count, comparison pages = %v, want %v", got, want)
			}
			t.Logf("one repair of a commit's pull requests sent %d GitHub requests (%v)", len(rig.stack.counter.Requests())-before, asked)
			wantCutReadThroughUnread(t, rig, originalFailure, 62)
		})
	}
}

func wantCutReadThroughUnread(t *testing.T, rig *historyRig, wantFailure string, numbers ...int32) {
	t.Helper()
	var heads []int32
	var source, reason, failure *string
	pool := rig.stack.rig.database.Pool
	if err := pool.QueryRow(t.Context(), `
		select array(select number from pull_request_heads where lower(repo) = lower($1) and number = any($3) order by number),
		       source, unread_reason, failure
		from (select lower($1) as repo, $2 as sha) asked
		left join commit_pull_coverage using (repo, sha)
	`, parityRepo, unheadedCommit, numbers).Scan(&heads, &source, &reason, &failure); err != nil {
		t.Fatalf("read the head rows and commit pull coverage: %v", err)
	}
	if len(heads) != 0 {
		t.Errorf("cut read-through stored head rows %v, want none", heads)
	}
	if source != nil {
		t.Errorf("cut read-through stored commit pull coverage %q, want unread", *source)
	}
	if reason == nil || *reason != "read_failed" {
		t.Errorf("cut read-through did not mark commit pull coverage as read_failed")
	}
	if failure == nil || !strings.Contains(*failure, wantFailure) {
		t.Errorf("cut read-through did not preserve the failure %q", wantFailure)
	}
}

// TestARecordedResultsHistoryReadStopsAtItsDeadline holds a comparison past the
// POST read-through's deadline. The result is recorded and the cut leaves an unread fact.
func TestARecordedResultsHistoryReadStopsAtItsDeadline(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(historyClockStart)
	rig := newHistoryRig(t, fixtureAppPEM(t), "REC", onTheClock(clock, 0))
	rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
	rig.histories.name(unheadedCommit, 62)
	rig.histories.holdComparisons(62)
	body := resultBody("k1", "pass", unheadedCommit, nil)
	delete(body, "role")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", body, "alice")
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.stack.rig.handler.ServeHTTP(response, request)
		recorded <- response
	}()
	rig.histories.awaitHeld(t, 1)
	awaitArmedAt(t, clock, "the read-through's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
	clock.Advance(testHistoryDeadline)
	if response := testwait.Receive(t, "the record's answer", recorded); response.Code != http.StatusCreated {
		t.Fatalf("record k1's pass: status=%d body=%s", response.Code, response.Body.String())
	}
	wantCutReadThroughUnread(t, rig, "stopped at its deadline", 62)
}

// TestARecordedResultsReadThroughAsksItsComparisonOnePageAtATime: a result recorded at the head of a
// pull request of 1,000 commits Dispatch holds no row of reads it through (readThroughPullRequests)
// under its GitHub deadline, production's 40 s of the server's clock from its start
// (resultsGitHubTimeout). The tenth commit trailers the issue, so the read takes the whole history,
// the comparison's four pages. The read-through carries no call slots and no width, so it asks the
// pages after page 1 one at a time: GitHub answers each call of the history late, and no two of the
// read-through's calls are under way at once. The record answers once every page is read, and the
// pull request's row is stored whole, crediting the issue.
func TestARecordedResultsReadThroughAsksItsComparisonOnePageAtATime(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(historyClockStart)
	rig := newHistoryRig(t, fixtureAppPEM(t), "REP", func(options *testServerOptions) { options.clock = clock })
	rig.histories.add(longHistory(62, unheadedCommit, 1_000, trailerAt(10, rig.issue)))
	rig.histories.name(unheadedCommit, 62)
	rig.histories.holdComparisons(62)
	rig.histories.slow(50 * time.Millisecond)
	body := resultBody("k1", "pass", unheadedCommit, nil)
	delete(body, "role")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", body, "alice")
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.stack.rig.handler.ServeHTTP(response, request)
		recorded <- response
	}()
	rig.histories.awaitHeld(t, 1)
	awaitArmedAt(t, clock, "the read-through's GitHub deadline", historyClockStart.Add(resultsGitHubTimeout))
	rig.histories.letGo()
	if response := testwait.Receive(t, "the record's answer", recorded); response.Code != http.StatusCreated {
		t.Fatalf("record k1's pass: status=%d body=%s", response.Code, response.Body.String())
	}
	if got := rig.histories.snapshot()[historyRoute(parityCompare, 62)]; got != 4 {
		t.Errorf("the read-through asked GitHub for %d pages of #62's comparison, want its 4", got)
	}
	rig.histories.wantPeak(t, 1, 1)
	if row := readStoredHistoryRow(t, rig.stack.rig.database, 62); !row.complete || !row.marked || row.issue != rig.issue {
		t.Errorf("the read-through stored #62 %s, want it whole, crediting %s", row, rig.issue)
	}
}

// TestTwoServersConvergeAfterOneReconcile checks that a second server uses the head and
// attribution stored by the first server's reconcile without calling GitHub.
func TestTwoServersConvergeAfterOneReconcile(t *testing.T) {
	t.Parallel()
	first := newHistoryRig(t, fixtureAppPEM(t), "TWO", nil)
	database := first.stack.rig.database
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	storeUnattributedHead(t, database, 62, pastHeadCommit)
	first.histories.add(longHistory(62, pastHeadCommit, 300, trailerAt(10, first.issue)))
	second := first.beside(t)
	reconcileUntil(t, first.stack.rig.deps, database, "the first server's reconcile to store #62 whole", func() (storedHistoryRow, bool) {
		row := readStoredHistoryRow(t, database, 62)
		return row, row.complete && row.marked && row.keysAt(pastHeadCommit)
	})
	settleAndQuiesce(t, first.stack.rig, first.stack.documentClock)
	read, asked := second.read(t, discoveryWriter, "the second server's read")
	wantComparedWith(t, read, "k1", pastHeadBasis)
	if len(asked) != 0 {
		t.Errorf("the second server asked GitHub %v, want nothing after the reconcile", asked)
	}
}
