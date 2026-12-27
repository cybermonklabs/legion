package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deadlineResults(t *testing.T, handler http.Handler, issue, path string) issueResults {
	t.Helper()
	upstream := httptest.NewServer(handler)
	testcleanup.Add(t, upstream.Close)
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	request.URL.Scheme, request.URL.Host = "http", upstream.Listener.Addr().String()
	request.RequestURI = ""
	client := upstream.Client()
	client.Timeout = 10 * time.Second
	started := time.Now()
	response, err := client.Do(request)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(response.Body)
		response.Body.Close()
	}
	elapsed := time.Since(started)
	t.Logf("cold %s HTTP elapsed=%s, error=%v", path, elapsed, err)
	if err != nil {
		t.Fatalf("cold %s failed the ten-second client deadline: %v", path, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cold %s status=%d body=%s", path, response.StatusCode, body)
	}
	if elapsed >= 8*time.Second {
		t.Errorf("cold %s elapsed=%s, want well inside the ten-second deadline (<8s)", path, elapsed)
	}
	var read issueResults
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode complete results body: %v; body=%s", err, body)
	}
	if read.Issue != issue || read.VerificationArtifactID == "" {
		t.Fatalf("results identity = %+v", read)
	}
	return read
}

func latencyResults(t *testing.T, handler http.Handler, issue, check string, count int) ([]string, []string) {
	t.Helper()
	var commits, ids []string
	for index := range count {
		sha := fmt.Sprintf("%040x", 0x100+index)
		response := recordResult(t, handler, issue, resultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s: status=%d body=%s", sha, response.Code, response.Body.String())
		}
		commits = append(commits, sha)
		ids = append(ids, decodeBody[recordedResult](t, response).Result.ID)
	}
	return commits, ids
}

func assertLatencyResults(t *testing.T, read issueResults, check string, ids []string, answer string) {
	t.Helper()
	for _, id := range ids {
		standsAt(t, read, check, id, "the historical result", answer, false)
	}
}

func heldFetches(t *testing.T) (hold func(), arrived chan struct{}, free func()) {
	t.Helper()
	arrived = make(chan struct{}, 32)
	release := make(chan struct{})
	free = sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	hold = func() {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
	return hold, arrived, free
}

type latencyCalls struct {
	mu             sync.Mutex
	counts         map[string]int
	inFlight, most int
}

func (c *latencyCalls) begin(key string) func() {
	c.mu.Lock()
	c.counts[key]++
	c.inFlight++
	c.most = max(c.most, c.inFlight)
	c.mu.Unlock()
	return func() { c.mu.Lock(); c.inFlight--; c.mu.Unlock() }
}

func (c *latencyCalls) maximum() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.most
}

func (c *latencyCalls) exact(t *testing.T, keys []string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	want := map[string]int{}
	for _, key := range keys {
		want[key] = 1
	}
	if !maps.Equal(c.counts, want) {
		t.Errorf("fetch counts = %v, want each commit exactly once: %v", c.counts, want)
	}
}

func TestCancelledResultsPrefetchLeavesNoClaimsOrStoredAnswers(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			held, arrived, free := heldFetches(t)
			var handler http.Handler
			var database *store.Store
			var served *server
			var github *commitPullsFake
			check, verification := "k1", parityBeforeMergeCheck
			if branch {
				check, verification = "d1", parityDefaultBranchCheck
				handler, database, served = resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(string, string) (int, string) { held(); return http.StatusOK, "diverged" })
			} else {
				handler, database, served, github = readThroughGitHub(t, parityRepo)
			}
			clock := standingResultsClock(served)
			issue := issueInRepository(t, handler, "CAN", parityRepo, "Cancel prefetch")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			commits, _ := latencyResults(t, handler, issue.Key, check, 17)
			awaitBackgroundWrites(t, served)
			if github != nil {
				github.answers(func(string, string) string { held(); return `[]` })
			}
			before := parityStored(t, database)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice").WithContext(ctx)
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); response <- answer }()
			for range 8 {
				testwait.Receive(t, "eight independent fetches to arrive together", arrived)
			}
			cancel()
			free()
			testwait.Receive(t, "the cancelled results read to return", response)
			if got := parityStored(t, database); got != before {
				t.Errorf("cancelled read changed stored answers\nbefore %s\nafter %s", before, got)
			}
			for _, sha := range commits {
				if served.commitPulls.Refuses(parityRepo, sha, clock.Now()) {
					t.Errorf("cancelled unapplied fetch claimed %s", sha)
				}
			}
		})
	}
}

func TestConcurrentResultsReadsShareTheProcessBound(t *testing.T) {
	t.Parallel()
	handler, _, served, github := readThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	var issues, commits []string
	for index := range 12 {
		issue := issueInRepository(t, handler, fmt.Sprintf("QB%c", 'A'+index), parityRepo, "Queued results")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
		sha := fmt.Sprintf("%040x", 0x900+index)
		response := recordResult(t, handler, issue.Key, resultBody("k1", "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record: %s", response.Body.String())
		}
		issues, commits = append(issues, issue.Key), append(commits, sha)
	}
	awaitBackgroundWrites(t, served)
	hold, arrived, free := heldFetches(t)
	calls := &latencyCalls{counts: map[string]int{}}
	github.answers(func(_, sha string) string {
		defer calls.begin(sha)()
		hold()
		return `[]`
	})
	responses := make(chan *httptest.ResponseRecorder, len(issues))
	start := func(issue string, ctx context.Context, answers chan<- *httptest.ResponseRecorder) {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(ctx)
		go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); answers <- answer }()
	}
	for _, issue := range issues[:8] {
		start(issue, t.Context(), responses)
	}
	for range 8 {
		testwait.Receive(t, "eight admitted reads to reach GitHub", arrived)
	}
	cancelled := make(chan *httptest.ResponseRecorder, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	start(issues[8], ctx, cancelled)
	for _, issue := range issues[9:] {
		start(issue, t.Context(), responses)
	}
	testwait.Span(t, 500*time.Millisecond, "the fake sees only requests that reached GitHub, not reads queued on the process slot channel; an incorrectly admitted read needs a network trip to reveal itself, and network I/O cannot run in a synctest bubble")
	if got := calls.maximum(); got != 8 {
		t.Errorf("simultaneous results fetches = %d, want exactly 8", got)
	}
	cancel()
	testwait.Receive(t, "a cancelled queued read to return while all slots remain held", cancelled)
	if served.commitPulls.Refuses(parityRepo, commits[8], served.resultsNow()) {
		t.Error("the cancelled queued read took a commit claim")
	}
	free()
	for range len(issues) - 1 {
		response := testwait.Receive(t, "every queued results read to finish", responses)
		if response.Code != http.StatusOK {
			t.Errorf("results status=%d body=%s", response.Code, response.Body.String())
		}
	}
	calls.exact(t, append(slices.Clone(commits[:8]), commits[9:]...))
	if got := calls.maximum(); got != 8 {
		t.Errorf("peak fetches = %d, want exactly 8", got)
	}
}

type poolCalls struct {
	mu         sync.Mutex
	owner      map[string]int
	asked      map[string]int
	held, most [3]int
	all, peak  int
}

func (c *poolCalls) begin(sha string) (first bool, end func()) {
	c.mu.Lock()
	read := c.owner[sha]
	c.asked[sha]++
	first = c.asked[sha] == 1
	c.held[read]++
	c.most[read] = max(c.most[read], c.held[read])
	c.all++
	c.peak = max(c.peak, c.all)
	c.mu.Unlock()
	return first, func() {
		c.mu.Lock()
		c.held[read]--
		c.all--
		c.mu.Unlock()
	}
}

func (c *poolCalls) now() (held [3]int, all int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held, c.all
}

func (c *poolCalls) peaks() (most [3]int, peak int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.most, c.peak
}

//nolint:paralleltest // its reads keep 64 fetches in flight, and each fetch holds a connection of the server's shared pool for its statements, more than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
func TestALoneReadFillsItsCallCapAndThreeReadsShareTheProcessPool(t *testing.T) {
	const readCap, processPool, commitsEach = 32, 64, 33
	handler, _, served, github := readThroughGitHub(t, parityRepo)
	standingResultsClock(served)
	calls := &poolCalls{owner: map[string]int{}, asked: map[string]int{}}
	var issues []string
	for read := range 3 {
		issue := issueInRepository(t, handler, fmt.Sprintf("POL%c", 'A'+read), parityRepo, "Reads that share the process's GitHub calls")
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityBeforeMergeCheck)
		for index := range commitsEach {
			sha := fmt.Sprintf("%040x", 0xd000+read*0x100+index)
			calls.owner[sha] = read
			if response := recordResult(t, handler, issue.Key, resultBody("k1", "pass", sha, nil)); response.Code != http.StatusCreated {
				t.Fatalf("record %s: status=%d body=%s", sha, response.Code, response.Body.String())
			}
		}
		issues = append(issues, issue.Key)
	}
	awaitBackgroundWrites(t, served)
	arrived := make(chan struct{}, 3*commitsEach)
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	github.waitsOn(func(r *http.Request, _, sha string) {
		first, end := calls.begin(sha)
		defer end()
		if first {
			arrived <- struct{}{}
		}
		select {
		case <-release:
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	})
	responses := make(chan *httptest.ResponseRecorder, len(issues))
	start := func(issue string) {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
		go func() { answer := httptest.NewRecorder(); handler.ServeHTTP(answer, request); responses <- answer }()
	}
	waiting := testwait.Context(t)
	held := func(count int, whose string) {
		for call := range count {
			select {
			case <-arrived:
			case <-waiting.Done():
				_, peak := calls.peaks()
				t.Fatalf("GitHub received %d of the %d calls %s holds at once (at most %d in flight)", call, count, whose, peak)
			}
		}
	}
	const quiet = "a call the bound should have refused shows itself only by a network trip to the stand-in, which cannot run in a synctest bubble"
	start(issues[0])
	held(readCap, "a lone read's cap")
	testwait.Span(t, 500*time.Millisecond, quiet)
	if each, all := calls.now(); each[0] != readCap || all != readCap {
		t.Errorf("a lone read of %d commits keeps %d GitHub calls in flight (%d in the process), want its cap of %d", commitsEach, each[0], all, readCap)
	}
	start(issues[1])
	start(issues[2])
	held(processPool-readCap, "the process pool's rest")
	testwait.Span(t, 500*time.Millisecond, quiet)
	if each, all := calls.now(); all != processPool {
		t.Errorf("three reads of %d commits each keep %d GitHub calls in flight (each read %v), want the process pool's %d", commitsEach, all, each, processPool)
	}
	free()
	for range issues {
		response := testwait.Receive(t, "each read to answer once its calls are let go", responses)
		if response.Code != http.StatusOK {
			t.Fatalf("results status=%d body=%s", response.Code, response.Body.String())
		}
		comparedNothing(t, decodeBody[issueResults](t, response), "k1", model.ReasonNoPullRequestOrBranch, model.PassStandsNo)
	}
	most, peak := calls.peaks()
	if peak != processPool || slices.Max(most[:]) != readCap {
		t.Errorf("the reads kept at most %d GitHub calls in flight (each read at most %v), want the pool's %d with no read past its cap of %d", peak, most, processPool, readCap)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	for sha := range calls.owner {
		if calls.asked[sha] != 1 {
			t.Errorf("the reads asked GitHub about %s %d times, want once", sha, calls.asked[sha])
		}
	}
}

func TestLegacyCIListingTakesAPoolSlotAndEndsAtTheSharedDeadline(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
	arrived, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	var entered sync.Once
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		gitHubRoute{
			pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
			handler: func(w http.ResponseWriter, r *http.Request) {
				entered.Do(func() { close(arrived) })
				select {
				case <-release:
					fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
			},
		})
	options.clock = clock
	options.stagedCI = true
	handler, database, _, served := newRegisteredTestServer(t, options)
	served.ciReadHold = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	issue := issueInRepository(t, handler, "CIPOOL", parityRepo, "Legacy CI takes a pool slot and ends at the shared deadline")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("c1", ciCheckKept))
	writeHead(t, database, parityRepo, 70, headCommit, "open", issue.Key)

	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()

	testwait.Receive(t, "the legacy check-runs listing to reach GitHub", arrived)
	if held := len(served.resultsCalls().calls); held != 1 {
		t.Errorf("shared results call pool holds %d calls during legacy check-runs listing, want 1", held)
	}
	clock.Advance(resultsGitHubTimeout)
	response := testwait.Receive(t, "the legacy CI read to end at the shared GitHub deadline", done)
	if response.Code != http.StatusOK {
		t.Fatalf("results status=%d body=%s", response.Code, response.Body.String())
	}
	check := checkOf(t, decodeBody[issueResults](t, response), "c1")
	if check.CI == nil || check.CI.State != model.CIStateUnread || check.CI.Case != ciCaseUnreadable {
		t.Fatalf("c1 CI after shared deadline = %+v, want unread/%s", check.CI, ciCaseUnreadable)
	}
	if !strings.Contains(check.CI.Detail, errResultsGitHubDeadline.Error()) {
		t.Errorf("c1's detail %q does not name the read's GitHub deadline, which ended its listing", check.CI.Detail)
	}
	if held := len(served.resultsCalls().calls); held != 0 {
		t.Errorf("shared results call pool still holds %d calls after legacy CI read ended, want 0", held)
	}
}

func TestTheMergeGateTakesItsGitHubCallsFromTheAPIsPool(t *testing.T) {
	t.Parallel()
	options, _ := resultsGitHubCountedOptions(t, map[string]bool{parityRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	_, _, deps, served := newRegisteredTestServer(t, options)
	if gate := NewGateReader(deps, nil).s.resultsCalls(); gate != served.resultsCalls() {
		t.Error("the merge gate's reads take their GitHub calls from a pool of their own, want the pool the API's results reads take theirs from")
	}
}
