package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type historyPull struct {
	number        int
	title, body   string
	baseRef, base string
	commits       []historyCommit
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
	encoded, err := json.Marshal(map[string]any{"status": "ahead", "total_commits": len(p.commits), "commits": historyEntries(p.commits[from:to])})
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

func (g *historyGitHub) change(number int, change func(pull *historyPull)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g.pulls[number])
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

func (g *historyGitHub) since(before map[string]int) map[string]int {
	made := map[string]int{}
	for key, count := range g.snapshot() {
		if count > before[key] {
			made[key] = count - before[key]
		}
	}
	return made
}

func historyCalls(made map[string]int, number int) int {
	return made[historyRoute(parityPullCommits, number)] + made[historyRoute(parityCompare, number)]
}

func wantStoodIn(t *testing.T, made map[string]int, commit string) {
	t.Helper()
	if made[pullsKey(parityRepo, commit)] != 1 || historyCalls(made, 62) != 0 {
		t.Errorf("the read asked GitHub %v, want the pull requests of %.7s once and no call of #62's history", made, commit)
	}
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

type provenHistory struct {
	head, base, issue, source string
	rule                      int
	keysHead                  string
	trailers, mentions        []string
	decided                   bool
}

func seedProven(t *testing.T, database *store.Store, row provenHistory) {
	t.Helper()
	var keysHead *string
	trailers, mentions := row.trailers, row.mentions
	if row.keysHead != "" {
		keysHead = &row.keysHead
		if trailers == nil {
			trailers = []string{}
		}
		if mentions == nil {
			mentions = []string{}
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at,
			attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head, attribution_history_decided)
		values ($1, 62, $2, 'legion/x', $3, 'open', $4, $5, 'Tidy the build', 'https://github.com/' || $1 || '/pull/62',
			'2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', $6, true, clock_timestamp(), $7, $8, $9, $10)
	`, parityRepo, row.head, row.base, row.issue, row.source, row.rule, trailers, mentions, keysHead, row.decided); err != nil {
		t.Fatalf("store %s#62 as a whole read stored it: %v", parityRepo, err)
	}
}

func unproveHistory(t *testing.T, database *store.Store, number int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set attribution_whole_read_at = null, attribution_commit_trailer_keys = null,
			attribution_commit_keys = null, attribution_commit_keys_head = null, attribution_history_decided = null
		where repo = $1 and number = $2`, parityRepo, number); err != nil {
		t.Fatalf("take the proof from %s#%d: %v", parityRepo, number, err)
	}
}

func owedLinkReads(t *testing.T, database *store.Store, number int) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from pull_request_link_reads where repo = lower($1) and number = $2`, parityRepo, number).Scan(&owed); err != nil {
		t.Fatalf("read the link reads owed for %s#%d: %v", parityRepo, number, err)
	}
	return owed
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

const movedFromHead = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"

var pastHeadBasis = fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)

// TestTheHistoryMemoAnswersEveryCredentialAlike: on a Dispatch that holds the process's memo of whole
// histories, pull request 62, of 300 commits whose tenth trailers the issue, stands unproven, so
// each read of the issue reads its history again. A read-only caller's reads fill nothing, so each
// costs the whole history, and so does the writer's read after them; the writer's fills the memo,
// and from then on every read, the read-only caller's and the writer's, answers it with no call of
// its commit list or its comparison. Each read answers alike. Between the reads the row's proof is
// taken again, so no stored whole read stands in for the history before the memo answers it.
func TestTheHistoryMemoAnswersEveryCredentialAlike(t *testing.T) {
	t.Parallel()
	rig := newHistoryRig(t, fixtureAppPEM(t), "MEMO", func(options *testServerOptions) {
		options.commitHistories = delivery.NewCommitHistories()
	})
	database := rig.stack.rig.database
	seedCutListHead(t, database, 62, unheadedCommit, rig.issue)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
	rig.histories.name(unheadedCommit, 62)
	want := model.CommitAtBasis + fmt.Sprintf(" pull request 62 at %.7s", unheadedCommit)
	for index, step := range []struct {
		caller discoveryCaller
		warm   bool
	}{
		{discoveryReadOnly, false}, {discoveryReadOnly, false}, {discoveryWriter, false},
		{discoveryReadOnly, true}, {discoveryWriter, true}, {discoveryReadOnly, true},
	} {
		before := rig.histories.snapshot()
		read, _ := rig.read(t, step.caller, fmt.Sprintf("read %d", index+1))
		rig.wantStands(t, read, "k1", passAtUnheaded, want)
		made := rig.histories.since(before)
		switch calls := historyCalls(made, 62); {
		case step.warm && calls != 0:
			t.Errorf("read %d, by %s, warm, made %d calls of #62's history (%v), want none", index+1, step.caller.who, calls, made)
		case !step.warm && made[historyRoute(parityCompare, 62)] != 2:
			t.Errorf("read %d, by %s, cold, read %d pages of #62's comparison (%v), want its 2", index+1, step.caller.who, made[historyRoute(parityCompare, 62)], made)
		}
		unproveHistory(t, database, 62)
	}
}

// TestARecordedResultsHistoryReadStopsAtItsDeadline: a result recorded at the head of a pull request
// of 300 commits Dispatch holds no row of reads it through (readThroughPullRequests), whose
// comparison GitHub holds past the read-through's GitHub deadline: the record answers once the
// deadline passes, and leaves the pull request's row incomplete and unread for the reconcile.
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
	if row := readStoredHistoryRow(t, rig.stack.rig.database, 62); row.complete || row.checked {
		t.Errorf("the read-through stored #62 %s, want it incomplete and unread, for the reconcile to read whole", row)
	}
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

func newStandInRow(t *testing.T, project string, row provenHistory, title, body string, trailered bool) (rig *historyRig, other string) {
	t.Helper()
	rig = newHistoryRig(t, fixtureAppPEM(t), project, nil)
	other = issueInRepository(t, rig.stack.rig.handler, project+"O", parityRepo, "Other work of the repository").Key
	switch row.issue {
	case "":
		row.issue = rig.issue
	case "other":
		row.issue = other
	}
	for i, key := range row.trailers {
		if key == "" {
			row.trailers[i] = rig.issue
		}
	}
	for i, key := range row.mentions {
		if key == "" {
			row.mentions[i] = rig.issue
		}
	}
	seedProven(t, rig.stack.rig.database, row)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	message := quietStep
	if trailered {
		message = trailerAt(10, rig.issue)
	}
	pull := longHistory(62, pastHeadCommit, 300, message)
	pull.title, pull.body = title, body
	rig.histories.add(pull)
	rig.histories.name(unheadedCommit, 62)
	return rig, other
}

// TestAProvenRowStandsInForTheHistory: pull request 62's row, proven by a whole history read at
// its head and base under this build's rule, with that history's keys, which trailer the issue,
// answers a read as that read would, with no call of the history, for the writer and the read-only
// caller; the writer's row stays complete and read, decided by its history, owes the merge window
// no link read, and keeps its keys, so a second read makes no history call either. A row whose
// body mention decides through the stand-in, its history naming no issue, makes no history call,
// and stores that its history decided; one whose title names the issue alone, which outranks the
// trailers, makes no history call and stores that its history did not decide. A row at another
// head, whose keys were read there, on another base, or of an older rule reads the history.
func TestAProvenRowStandsInForTheHistory(t *testing.T) {
	t.Parallel()
	proven := func() provenHistory {
		return provenHistory{
			head: pastHeadCommit, base: "main", source: "commit_message", rule: delivery.AttributionRuleVersion,
			keysHead: pastHeadCommit, trailers: []string{""}, mentions: []string{""}, decided: true,
		}
	}
	t.Run("at its head and base", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, _ := newStandInRow(t, "PRS", proven(), "Tidy the build", "", true)
			database := rig.stack.rig.database
			before := rig.histories.snapshot()
			read, _ := rig.read(t, caller, "the read")
			wantComparedWith(t, read, "k1", pastHeadBasis)
			wantStoodIn(t, rig.histories.since(before), unheadedCommit)
			if caller == discoveryWriter {
				row := readStoredHistoryRow(t, database, 62)
				if !row.complete || !row.marked || !row.checked || !row.historyDecided() || !row.keysAt(pastHeadCommit) || row.issue != rig.issue {
					t.Errorf("the writer stored #62 %s, want it credited to %s, complete, read and decided by its history, with its keys", row, rig.issue)
				}
				if owed := owedLinkReads(t, database, 62); owed != 0 {
					t.Errorf("the writer's read owes the merge window %d reads of #62, want none", owed)
				}
			}
			rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			rig.histories.name(secondUnheadedCommit, 62)
			before = rig.histories.snapshot()
			read, _ = rig.read(t, caller, "a second read")
			wantComparedWith(t, read, "k1", pastHeadBasis)
			wantStoodIn(t, rig.histories.since(before), secondUnheadedCommit)
		})
	})
	t.Run("a body mention it decides through", func(t *testing.T) {
		t.Parallel()
		row := proven()
		row.source, row.trailers, row.mentions = "title_body", []string{}, []string{}
		rig, _ := newStandInRow(t, "PRT", row, "", "", false)
		rig.histories.change(62, func(pull *historyPull) { pull.body = "Follows " + rig.issue + "." })
		database := rig.stack.rig.database
		before := rig.histories.snapshot()
		read, _ := rig.read(t, discoveryWriter, "the read")
		wantComparedWith(t, read, "k1", pastHeadBasis)
		wantStoodIn(t, rig.histories.since(before), unheadedCommit)
		if stored := readStoredHistoryRow(t, database, 62); !stored.complete || !stored.historyDecided() || stored.source != "title_body" {
			t.Errorf("the writer stored #62 %s, want it credited by its body, complete and decided by its history", stored)
		}
	})
	t.Run("a title naming the issue alone decides with no history read", func(t *testing.T) {
		t.Parallel()
		row := proven()
		row.source, row.trailers, row.mentions = "title_body", []string{}, []string{}
		rig, _ := newStandInRow(t, "PRN", row, "", "", false)
		rig.histories.change(62, func(pull *historyPull) { pull.title = rig.issue + " the work" })
		database := rig.stack.rig.database
		before := rig.histories.snapshot()
		read, _ := rig.read(t, discoveryWriter, "the read")
		wantComparedWith(t, read, "k1", pastHeadBasis)
		wantStoodIn(t, rig.histories.since(before), unheadedCommit)
		if stored := readStoredHistoryRow(t, database, 62); !stored.complete || stored.historyDecided() || stored.source != "title_body" {
			t.Errorf("the writer stored #62 %s, want it credited by its title, complete and not decided by its history", stored)
		}
	})
	for _, row := range []struct {
		name   string
		change func(row *provenHistory)
	}{
		{"a moved head, whose keys were read at another head", func(row *provenHistory) { row.head, row.keysHead = movedFromHead, movedFromHead }},
		{"another base", func(row *provenHistory) { row.base = "release" }},
		{"an older rule", func(row *provenHistory) { row.rule = delivery.AttributionRuleVersion - 1 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seeded := proven()
			row.change(&seeded)
			rig, _ := newStandInRow(t, "PRR", seeded, "Tidy the build", "", true)
			before := rig.histories.snapshot()
			read, _ := rig.read(t, discoveryWriter, "the read")
			wantComparedWith(t, read, "k1", pastHeadBasis)
			if made := rig.histories.since(before); made[historyRoute(parityCompare, 62)] != 2 {
				t.Errorf("the read asked GitHub %v, want #62's history read whole", made)
			}
		})
	}
}

// TestABodyEditAtTheSameHeadReattributesWithNoHistoryCall: pull request 62's row, proven by a whole
// history read at its head and base whose commit trailer credits the issue. A body edit at the same
// head trailers the other issue: the read credits the other issue and makes no history call, and the
// writer stores that its history did not decide the credit, its keys kept; so does a title edit that
// names the other issue alone, which outranks the stored commit trailer. A body mention of the other
// issue added at the same head is outranked by the stored commit trailer: the read credits the issue
// still, with no call.
func TestABodyEditAtTheSameHeadReattributesWithNoHistoryCall(t *testing.T) {
	t.Parallel()
	row := func() provenHistory {
		return provenHistory{
			head: pastHeadCommit, base: "main", source: "commit_message", rule: delivery.AttributionRuleVersion,
			keysHead: pastHeadCommit, trailers: []string{""}, mentions: []string{""}, decided: true,
		}
	}
	t.Run("a body trailer naming the other issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newStandInRow(t, "BEB", row(), "Tidy the build", "", true)
			rig.histories.change(62, func(pull *historyPull) { pull.body = "Dispatch: " + other })
			before := rig.histories.snapshot()
			read, _ := rig.read(t, caller, "the read after the edit")
			wantComparedWith(t, read, "k1")
			wantStoodIn(t, rig.histories.since(before), unheadedCommit)
			if caller == discoveryWriter {
				stored := readStoredHistoryRow(t, rig.stack.rig.database, 62)
				if stored.issue != other || !stored.complete || stored.historyDecided() || !stored.keysAt(pastHeadCommit) {
					t.Errorf("the writer stored #62 %s, want it credited to %s, complete, not decided by its history, its keys kept", stored, other)
				}
			}
		})
	})
	t.Run("a body mention of the other issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newStandInRow(t, "BET", row(), "", "", true)
			rig.histories.change(62, func(pull *historyPull) { pull.body = "Follows " + other + "." })
			before := rig.histories.snapshot()
			read, _ := rig.read(t, caller, "the read after the edit")
			wantComparedWith(t, read, "k1", pastHeadBasis)
			wantStoodIn(t, rig.histories.since(before), unheadedCommit)
		})
	})
	t.Run("a title naming the other issue alone", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newStandInRow(t, "BEN", row(), "", "", true)
			rig.histories.change(62, func(pull *historyPull) { pull.title = other + " the work" })
			before := rig.histories.snapshot()
			read, _ := rig.read(t, caller, "the read after the edit")
			wantComparedWith(t, read, "k1")
			wantStoodIn(t, rig.histories.since(before), unheadedCommit)
			if caller == discoveryWriter {
				stored := readStoredHistoryRow(t, rig.stack.rig.database, 62)
				if stored.issue != other || !stored.complete || stored.historyDecided() || !stored.keysAt(pastHeadCommit) {
					t.Errorf("the writer stored #62 %s, want it credited to %s, complete, not decided by its history, its keys kept", stored, other)
				}
			}
		})
	})
}

// TestARemovedStrongerSourceFallsToTheStoredKeys: pull request 62's row credits the other issue by
// a body trailer, beside the keys of the whole history read at its head and base, whose commit
// trailer names the issue. The trailer removed from the body at the same head, the stored commit
// trailer decides: the writer and the read-only caller credit the issue with no history call, and
// the writer's row stays complete and read and owes the merge window no link read.
func TestARemovedStrongerSourceFallsToTheStoredKeys(t *testing.T) {
	t.Parallel()
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newStandInRow(t, "RSS", provenHistory{
			head: pastHeadCommit, base: "main", issue: "other", source: "title_body", rule: delivery.AttributionRuleVersion,
			keysHead: pastHeadCommit, trailers: []string{""}, mentions: []string{""},
		}, "Tidy the build", "", true)
		database := rig.stack.rig.database
		before := rig.histories.snapshot()
		read, _ := rig.read(t, caller, "the read after the trailer went")
		wantComparedWith(t, read, "k1", pastHeadBasis)
		wantStoodIn(t, rig.histories.since(before), unheadedCommit)
		if caller == discoveryWriter {
			if stored := readStoredHistoryRow(t, database, 62); stored.issue != rig.issue || !stored.complete || !stored.checked {
				t.Errorf("the writer stored #62 %s, want it credited to %s, complete and read", stored, rig.issue)
			}
			if owed := owedLinkReads(t, database, 62); owed != 0 {
				t.Errorf("the writer's read owes the merge window %d reads of #62, want none", owed)
			}
		}
	})
}

// TestARowProvenWithoutAHistoryReadsItOnceItsSourceGoes: pull request 62's row credits the other
// issue, proven by an external link, or by a body trailer, with no keys: once the link or the
// trailer is gone at the same head, while the history trailers the issue, the writer's read reads
// the history and credits the issue. After a push the writer stores from a body trailer, the keys of
// the head before it are not used: once that trailer is gone too, the read reads the history at the
// new head.
func TestARowProvenWithoutAHistoryReadsItOnceItsSourceGoes(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"external_link", "title_body"} {
		t.Run("proven by "+source, func(t *testing.T) {
			t.Parallel()
			rig, _ := newStandInRow(t, "RPW", provenHistory{
				head: pastHeadCommit, base: "main", issue: "other", source: source, rule: delivery.AttributionRuleVersion,
			}, "Tidy the build", "", true)
			before := rig.histories.snapshot()
			read, _ := rig.read(t, discoveryWriter, "the read once the source is gone")
			wantComparedWith(t, read, "k1", pastHeadBasis)
			if made := rig.histories.since(before); made[historyRoute(parityCompare, 62)] != 2 {
				t.Errorf("the read asked GitHub %v, want #62's history read whole", made)
			}
		})
	}
	t.Run("after a push decided by a body trailer", func(t *testing.T) {
		t.Parallel()
		rig, other := newStandInRow(t, "RPP", provenHistory{
			head: movedFromHead, base: "main", issue: "other", source: "commit_message", rule: delivery.AttributionRuleVersion,
			keysHead: movedFromHead, decided: true,
		}, "Tidy the build", "", true)
		database := rig.stack.rig.database
		if _, err := database.Pool.Exec(context.Background(), `
			update pull_request_heads set attribution_commit_trailer_keys = array[$2], attribution_commit_keys = array[$2]
			where repo = $1 and number = 62`, parityRepo, other); err != nil {
			t.Fatalf("store the old head's keys naming %s: %v", other, err)
		}
		rig.histories.change(62, func(pull *historyPull) { pull.body = "Dispatch: " + other })
		read, _ := rig.read(t, discoveryWriter, "the read of the push")
		wantComparedWith(t, read, "k1")
		if stored := readStoredHistoryRow(t, database, 62); stored.head != pastHeadCommit || stored.issue != other || stored.keysHead != nil {
			t.Fatalf("the push's write stored #62 %s, want it at %.7s credited to %s by its body, with no keys", stored, pastHeadCommit, other)
		}
		rig.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
		rig.histories.change(62, func(pull *historyPull) { pull.body = "" })
		rig.histories.name(secondUnheadedCommit, 62)
		before := rig.histories.snapshot()
		read, _ = rig.read(t, discoveryWriter, "the read once the body trailer is gone")
		wantComparedWith(t, read, "k1", pastHeadBasis)
		if made := rig.histories.since(before); made[historyRoute(parityCompare, 62)] != 2 {
			t.Errorf("the read asked GitHub %v, want #62's history at its new head read whole", made)
		}
	})
}

// TestTwoServersConvergeAfterOneReconcile: two Dispatch servers on one database. Pull request 62's
// row stands unread and incomplete; one pass of the first server's reconcile reads its history of
// 300 commits, whose tenth trailers the issue, and stores the row with its marker and keys. The
// second server's read of a result commit GitHub names 62 for then answers from that row with no
// call of the history.
func TestTwoServersConvergeAfterOneReconcile(t *testing.T) {
	t.Parallel()
	first := newHistoryRig(t, fixtureAppPEM(t), "TWO", nil)
	database := first.stack.rig.database
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	storeUnattributedHead(t, database, 62, pastHeadCommit)
	first.histories.add(longHistory(62, pastHeadCommit, 300, trailerAt(10, first.issue)))
	second := first.beside(t)
	second.histories.add(longHistory(62, pastHeadCommit, 300, trailerAt(10, first.issue)))
	reconcileUntil(t, first.stack.rig.deps, database, "the first server's reconcile to store #62 whole", func() (storedHistoryRow, bool) {
		row := readStoredHistoryRow(t, database, 62)
		return row, row.complete && row.marked && row.keysAt(pastHeadCommit)
	})
	settleAndQuiesce(t, first.stack.rig, first.stack.documentClock)
	second.histories.name(unheadedCommit, 62)
	read, _ := second.read(t, discoveryWriter, "the second server's read")
	wantComparedWith(t, read, "k1", pastHeadBasis)
	wantStoodIn(t, second.histories.snapshot(), unheadedCommit)
}
