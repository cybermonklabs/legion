package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both rows measure the real ten-second HTTP client contract, so they run without parallel
// package load. Twelve independent 1100 ms fetches cost the old serial route over thirteen
// seconds; eight workers need two rounds. Each row holds its read to eight calls
// (server.resultsCallSlots), the width it counts. The response is read in full under the client
// deadline.
//
//nolint:paralleltest // this test measures the ten-second HTTP client deadline.
func TestColdCommitDiscoveryHTTPFinishesInsideTheDaemonDeadline(t *testing.T) {
	handler, database, served, github := readThroughGitHub(t, parityRepo)
	served.resultsCallSlots = 8
	clock := standingResultsClock(served)
	issue := issueInRepository(t, handler, "LCP", parityRepo, "Historical commits")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	commits, ids := latencyResults(t, handler, issue.Key, "k1", 12)
	// The current head is a stored basis. Every old result is off it and must be discovered,
	// including when another check repeats the same commits.
	writeHead(t, database, parityRepo, 97, newHeadCommit, "open", issue.Key)
	newest := decodeBody[recordedResult](t, recordResult(t, handler, issue.Key, resultBody("k1", "pass", newHeadCommit, nil))).Result.ID
	for _, sha := range commits {
		recordResult(t, handler, issue.Key, resultBody("k3", "pass", sha, nil))
	}
	awaitBackgroundWrites(t, served)
	expected := readResults(t, handler, issue.Key)
	forgetCommitPullReads(t, served)
	served.branches = delivery.Branches{}
	calls := &latencyCalls{counts: map[string]int{}}
	github.answers(func(repo, sha string) string {
		defer calls.begin(sha)()
		timer := time.NewTimer(1100 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-t.Context().Done():
		}
		return openPullAt(97, issue.Key)(repo, newHeadCommit)
	})
	read := deadlineResults(t, handler, issue.Key, "commit discovery")
	if !reflect.DeepEqual(read, expected) {
		t.Errorf("cold discovery body differs from the undelayed serial answer\n got %+v\nwant %+v", read, expected)
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	standsAt(t, read, "k1", newest, "the stored current head", model.CommitAtBasis, false)
	for _, check := range read.Checks {
		if got := parityBases(check); !slices.Equal(got, []string{fmt.Sprintf("pull request 97 at %.7s", newHeadCommit)}) {
			t.Errorf("%s bases = %v", check.BlockID, got)
		}
	}
	calls.exact(t, commits)
	if got := calls.maximum(); got != 8 {
		t.Errorf("commit fetches in flight = %d, want exactly 8", got)
	}
	for _, sha := range commits {
		if !served.commitPulls.Refuses(parityRepo, sha, clock.Now().Add(delivery.CommitPullSettledFor-time.Nanosecond)) {
			t.Errorf("%s was not settled for the full span", sha)
		}
	}
	if got := parityRows(t, database); !maps.Equal(got, map[string]bool{fmt.Sprintf("pull request head %s#97 at %s, base main, open, issue %s", parityRepo, newHeadCommit, issue.Key): true}) {
		t.Errorf("stored rows = %v, want only the unchanged current head", got)
	}
}

//nolint:paralleltest // this test measures the ten-second HTTP client deadline.
func TestColdDefaultBranchHTTPFinishesInsideTheDaemonDeadline(t *testing.T) {
	calls := &latencyCalls{counts: map[string]int{}}
	var slow bool
	handler, database, served := resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(base, sha string) (int, string) {
		if base != "main" {
			t.Errorf("comparison base = %q, want main", base)
		}
		if slow {
			defer calls.begin(sha)()
			timer := time.NewTimer(1100 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-t.Context().Done():
			}
		}
		return http.StatusOK, "diverged"
	}, nil)
	served.resultsCallSlots = 8
	clock := standingResultsClock(served)
	issue := issueInRepository(t, handler, "LCB", parityRepo, "Historical branch comparisons")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", parityDefaultBranchCheck)
	commits, ids := latencyResults(t, handler, issue.Key, "d1", 12)
	awaitBackgroundWrites(t, served)
	expected := readResults(t, handler, issue.Key)
	if _, err := database.Pool.Exec(t.Context(), `delete from branch_commits`); err != nil {
		t.Fatal(err)
	}
	served.branches = delivery.Branches{}
	// All dependency state is cold again for the timed real HTTP read.
	slow = true
	read := deadlineResults(t, handler, issue.Key, "default-branch comparison")
	if !reflect.DeepEqual(read, expected) {
		t.Errorf("cold comparison body differs from the undelayed serial answer\n got %+v\nwant %+v", read, expected)
	}
	assertLatencyResults(t, read, "d1", ids, model.CommitOtherCommit)
	check := checkOf(t, read, "d1")
	if check.PassStands.Answer != model.PassStandsNo || !slices.Equal(parityBases(check), []string{"branch main"}) {
		t.Errorf("branch check = %+v", check)
	}
	calls.exact(t, commits)
	if got := calls.maximum(); got != 8 {
		t.Errorf("branch fetches in flight = %d, want exactly 8", got)
	}
	want := map[string]bool{}
	for _, sha := range commits {
		want[fmt.Sprintf("branch answer %s main %s on the branch: f", parityRepo, sha)] = true
	}
	if got := parityRows(t, database); !maps.Equal(got, want) {
		t.Errorf("stored branch answers = %v, want %v", got, want)
	}
	var stamped int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from branch_commits where checked_at = $1 and not on_branch`, clock.Now()).Scan(&stamped); err != nil || stamped != len(commits) {
		t.Errorf("fresh negative branch answers = %d, %v, want %d", stamped, err, len(commits))
	}
}

// deadlineResults uses the complete real HTTP route and the daemon's actual client bound,
// including reading the response body. It logs a failure's elapsed time before stopping.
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

// A held batch proves concurrency by arrival order rather than a wall-clock speed threshold. Each
// read is held to eight calls (server.resultsCallSlots), the batch the row waits for, and its
// caller leaves once the batch has arrived. A writer's fetches of commits' pull requests in flight
// then run on: their eight answers land whole and are kept and recorded for every process, while
// the nine commits whose fetch had not started are neither asked about nor claimed. A branch
// compare's fetches end with the caller and leave no claims or stored answers.
func TestACancelledResultsPrefetchKeepsOnlyTheCommitAnswersItHadInFlight(t *testing.T) {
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
				handler, database, served = resultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(string, string) (int, string) { held(); return http.StatusOK, "diverged" }, nil)
			} else {
				handler, database, served, github = readThroughGitHub(t, parityRepo)
			}
			served.resultsCallSlots = 8
			clock := standingResultsClock(served)
			issue := issueInRepository(t, handler, "CAN", parityRepo, "Cancel prefetch")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
			commits, _ := latencyResults(t, handler, issue.Key, check, 17)
			awaitBackgroundWrites(t, served)
			var mu sync.Mutex
			var asked []string
			if github != nil {
				github.answers(func(_, sha string) string {
					mu.Lock()
					asked = append(asked, sha)
					mu.Unlock()
					held()
					return `[]`
				})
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
			if branch {
				if got := parityStored(t, database); got != before {
					t.Errorf("cancelled read changed stored answers\nbefore %s\nafter %s", before, got)
				}
				for _, sha := range commits {
					if served.commitPulls.Refuses(parityRepo, sha, clock.Now()) {
						t.Errorf("cancelled unapplied fetch claimed %s", sha)
					}
				}
				return
			}
			mu.Lock()
			inFlight := slices.Clone(asked)
			mu.Unlock()
			if len(inFlight) != 8 {
				t.Errorf("the cancelled read asked GitHub about %d commits, want the 8 whose fetches were in flight at the cancel", len(inFlight))
			}
			answered, err := delivery.AnsweredCommitPulls(t.Context(), database.Pool, commits, clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, sha := range commits {
				fetched := slices.Contains(inFlight, sha)
				if _, recorded := answered[[2]string{parityRepo, sha}]; recorded != fetched {
					t.Errorf("the cancelled read recorded %s answered for every process %t, want %t (in flight at the cancel: %t)", sha, recorded, fetched, fetched)
				}
				if claimed := served.commitPulls.Refuses(parityRepo, sha, clock.Now()); claimed != fetched {
					t.Errorf("the cancelled read left %s claimed %t, want %t (in flight at the cancel: %t)", sha, claimed, fetched, fetched)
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
	// A channel shows its holders, not its waiters; network I/O excludes synctest. As in
	// delivery's job-slot test, allow an incorrectly admitted ninth read to reach the stand-in.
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
