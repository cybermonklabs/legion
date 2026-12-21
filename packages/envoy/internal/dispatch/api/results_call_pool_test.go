package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_call_pool_test.go holds the process's pool of results calls (resultsCallPool): a lone
// read keeps up to its cap (resultsReadCallCap) of them in flight, the process never more than the
// pool holds, with the merge bot's gate reader, the check-run reads and the branch compares, holds
// compares and default-branch reads among them, a read waits only for a free call, and a
// check-run read's wait for one ends at that read's own bound.

// poolHoldBound is how long a row waits for the calls it holds at GitHub to reach the number the
// pool lets through, or for the answer of a request that waits for no call. A correct read gets
// there in milliseconds; a read held narrower, or one waiting for a call it should not wait for,
// never does, and the row then lets every call go and fails naming what it saw, well inside the
// GitHub client's own timeout.
const poolHoldBound = 5 * time.Second

// poolQuietSpan is how long a row watches, once the calls it holds fill what the pool lets through,
// for a call past it (poolQuietWhy).
const poolQuietSpan = 500 * time.Millisecond

// poolQuietWhy is why a row holds poolQuietSpan rather than reading state or a later action's
// effect.
const poolQuietWhy = "a channel shows the calls it holds, not the calls waiting on it, so a call let past the pool shows itself only " +
	"by a network trip to the stand-in, and network I/O cannot run in a synctest bubble"

// poolCIHeads is how many open heads the check-run rows' check is read at: ciHeadReadConcurrency,
// the heads the check-run read reads at once.
const poolCIHeads = ciHeadReadConcurrency

// poolRepositoryKey is the key the stand-in counts a read of repo's default branch under
// (poolGitHub).
func poolRepositoryKey(repo string) string { return "the repository " + repo }

// poolBranchCheck is p1, a before_merge check that names the branch writeHead's rows are on, so
// the gate reader also makes its ordinary read of the issue (GateReader.resultsOfChecks).
const poolBranchCheck = ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/work\"}\nThe part passes at its own head.\n:::\n"

// poolGitHub is the GitHub of the call pool's rows: an App installed on every repository, each
// with main as its default branch, that answers each call the pool bounds (a commit's pull
// requests, none; a comparison, diverged; a repository's read; a commit's check runs, a success of
// ciCheckRun where a row set one) and counts those in flight at once, over all and for each read
// by the read a row named for the call's key (owns): a commit's pull requests and check runs by
// the commit, a comparison by its side that is not main, a repository's read by poolRepositoryKey.
// It holds each call of the reads a row holds (hold), announcing its key on arrived, until the row
// lets it go (letGoOf) or lets every call go (letGo).
type poolGitHub struct {
	mu       sync.Mutex
	owners   map[string]string
	held     map[string]bool
	waiting  map[string]chan struct{}
	runs     map[string]int64
	inFlight map[string]int
	peaks    map[string]int
	total    int
	peak     int
	arrived  chan string
}

func newPoolGitHub(t *testing.T) *poolGitHub {
	t.Helper()
	g := &poolGitHub{
		owners: map[string]string{}, held: map[string]bool{}, waiting: map[string]chan struct{}{}, runs: map[string]int64{},
		inFlight: map[string]int{}, peaks: map[string]int{}, arrived: make(chan string, 512),
	}
	testcleanup.Add(t, g.letGo)
	return g
}

// upstream is the stand-in's address, which serves until t ends.
func (g *poolGitHub) upstream(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(parityInstallation, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
	})
	mux.HandleFunc(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc(parityCommit, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc(parityRepository, g.call(func(r *http.Request) string { return poolRepositoryKey(standInRepo(r)) },
		func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, standInRepo(r))
		}))
	mux.HandleFunc(parityPulls, g.call(func(r *http.Request) string { return r.PathValue("sha") },
		func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) }))
	mux.HandleFunc(parityCompare, g.call(func(r *http.Request) string {
		base, head := compareSides(r)
		if base == "main" {
			return head
		}
		return base
	}, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"diverged"}`) }))
	mux.HandleFunc(parityCheckRuns, g.call(func(r *http.Request) string { return r.PathValue("sha") }, g.serveCheckRuns))
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func (g *poolGitHub) serveCheckRuns(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	id, set := g.runs[r.PathValue("sha")]
	g.mu.Unlock()
	runs := []map[string]any{}
	if set && r.URL.Query().Get("page") == "1" {
		runs = append(runs, completedRun(id, ciCheckRun, "success"))
	}
	body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// call counts each request of a route under the read that owns its key (keyOf) while it is in
// flight, holds it where its read is held, and answers it with answer.
func (g *poolGitHub) call(keyOf func(*http.Request) string, answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := keyOf(r)
		g.mu.Lock()
		read := g.owners[key]
		g.inFlight[read]++
		g.peaks[read] = max(g.peaks[read], g.inFlight[read])
		g.total++
		g.peak = max(g.peak, g.total)
		var wait chan struct{}
		if g.held[read] {
			wait = make(chan struct{})
			g.waiting[key] = wait
		}
		g.mu.Unlock()
		defer func() {
			g.mu.Lock()
			g.inFlight[read]--
			g.total--
			g.mu.Unlock()
		}()
		if wait != nil {
			g.arrived <- key
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			}
		}
		answer(w, r)
	}
}

// owns counts each call about one of keys as read's.
func (g *poolGitHub) owns(read string, keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, key := range keys {
		g.owners[key] = read
	}
}

// ownerOf is the read that owns key.
func (g *poolGitHub) ownerOf(key string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.owners[key]
}

// passesAt makes GitHub list a success of ciCheckRun, run id, at sha.
func (g *poolGitHub) passesAt(sha string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = id
}

// hold holds each call of reads from now on.
func (g *poolGitHub) hold(reads ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, read := range reads {
		g.held[read] = true
	}
}

// letGoOf answers the held call of key.
func (g *poolGitHub) letGoOf(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if wait, held := g.waiting[key]; held {
		close(wait)
		delete(g.waiting, key)
	}
}

// letGo answers every held call, and holds none from now on.
func (g *poolGitHub) letGo() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, wait := range g.waiting {
		close(wait)
		delete(g.waiting, key)
	}
	g.held = map[string]bool{}
}

// reset forgets the peaks the row's setup made, so the row counts only its own reads' calls.
func (g *poolGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.peaks, g.peak = map[string]int{}, g.total
}

// awaitHeld waits for count calls to be held, each within poolHoldBound of the one before, and
// answers the keys of those that came, in the order they came, and whether all of them did.
func (g *poolGitHub) awaitHeld(count int) ([]string, bool) {
	var keys []string
	for range count {
		key, came := testwait.Within(g.arrived, poolHoldBound)
		if !came {
			return keys, false
		}
		keys = append(keys, key)
	}
	return keys, true
}

// mostInFlight is the most calls in flight at once since the last reset.
func (g *poolGitHub) mostInFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

// peakOf is the most of read's calls in flight at once since the last reset.
func (g *poolGitHub) peakOf(read string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peaks[read]
}

// inFlightOf is how many calls of reads are in flight now.
func (g *poolGitHub) inFlightOf(reads ...poolRead) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, read := range reads {
		total += g.inFlight[read.name]
	}
	return total
}

// poolRig is a Dispatch holding an App key whose GitHub is a poolGitHub, its results clock standing
// (standingResultsClock) and parityRepo's default branch read, so a read's first calls are those
// of its results.
type poolRig struct {
	handler http.Handler
	served  *server
	deps    Deps
	github  *poolGitHub
	issues  int
}

func newPoolRig(t *testing.T) *poolRig {
	t.Helper()
	github := newPoolGitHub(t)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: github.upstream(t),
	})
	standingResultsClock(served)
	warmDefaultBranch(t, served, parityRepo)
	return &poolRig{handler: handler, served: served, deps: deps, github: github}
}

// warmDefaultBranch reads repo's default branch into served's cache (server.branches), as a read
// within delivery.BranchCommitStaleAfter before would have.
func warmDefaultBranch(t *testing.T, served *server, repo string) {
	t.Helper()
	if branch, read, err := served.branches.DefaultBranchOf(t.Context(), served.deps.GitHub, repo, served.resultsNow()); read != delivery.RepositoryReadable || branch != "main" {
		t.Fatalf("read the default branch of %s: %q, %v, %v; want main, readable", repo, branch, read, err)
	}
}

// poolRead is one issue a row reads: its key, and the commits of its results with their ids, each
// commit's calls counted as name's (poolGitHub.owns).
type poolRead struct {
	name, issue  string
	commits, ids []string
}

// issue makes an issue of project in repo whose Verification document is verification, with a
// pass of check at each of count commits of its own.
func (r *poolRig) issue(t *testing.T, name, project, repo, verification, check string, count int) poolRead {
	t.Helper()
	issue := issueInRepository(t, r.handler, project, repo, "Reads that share the process's calls")
	uploadDocument(t, r.handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	r.issues++
	read := poolRead{name: name, issue: issue.Key}
	for index := range count {
		sha := fmt.Sprintf("%02x%038x", 0xa0+r.issues, index)
		response := recordResult(t, r.handler, issue.Key, resultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record a pass of %s at %s: status=%d body=%s", check, sha, response.Code, response.Body.String())
		}
		read.commits = append(read.commits, sha)
		read.ids = append(read.ids, decodeBody[recordedResult](t, response).Result.ID)
	}
	r.github.owns(name, read.commits...)
	awaitBackgroundWrites(t, r.served)
	return read
}

// fillers are the two reads of 32 commits each that hold, between them, every call of the pool.
func (r *poolRig) fillers(t *testing.T) []poolRead {
	t.Helper()
	return []poolRead{
		r.issue(t, "the first filler", "POOLFA", parityRepo, parityBeforeMergeCheck, "k1", resultsReadCallCap),
		r.issue(t, "the second filler", "POOLFB", parityRepo, parityBeforeMergeCheck, "k1", resultsReadCallCap),
	}
}

// fill starts fillers, whose calls GitHub holds, and waits until their calls fill the pool,
// answering the keys of those calls in the order they came and the fillers' answers.
func (r *poolRig) fill(t *testing.T, fillers []poolRead) ([]string, []<-chan *httptest.ResponseRecorder) {
	t.Helper()
	answers := make([]<-chan *httptest.ResponseRecorder, len(fillers))
	for index, filler := range fillers {
		answers[index] = r.start(t, filler)
	}
	keys, full := r.github.awaitHeld(resultsCallPoolSize)
	if !full {
		r.github.letGo()
		t.Fatalf("the two fillers held %d calls at GitHub, want every one of the pool's %d", len(keys), resultsCallPoolSize)
	}
	return keys, answers
}

// ciIssue makes an issue of project whose Verification document holds c1, a check CI proves, open
// at heads commits of its own, each passing c1's run, its check runs counted as name's.
func (r *poolRig) ciIssue(t *testing.T, name, project string, heads int) poolRead {
	t.Helper()
	read := r.issue(t, name, project, parityRepo, ciCheckBlock("c1", ciCheckKept), "c1", 0)
	for index := range heads {
		sha := fmt.Sprintf("c1%038x", r.issues*100+index)
		writeHead(t, r.served.deps.Store, parityRepo, 100+index, sha, "open", read.issue)
		r.github.passesAt(sha, int64(5000+index))
		read.commits = append(read.commits, sha)
	}
	r.github.owns(name, read.commits...)
	return read
}

// start starts the results read of read's issue, and answers where its response arrives.
func (r *poolRig) start(t *testing.T, read poolRead) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+read.issue+"/results", nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

// finish is read's answer, each of whose results of check stands at another commit.
func (r *poolRig) finish(t *testing.T, read poolRead, check string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	response := testwait.Receive(t, "the read of "+read.name+" to answer", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s: status=%d body=%s", read.name, response.Code, response.Body.String())
	}
	assertLatencyResults(t, decodeBody[issueResults](t, response), check, read.ids, model.CommitOtherCommit)
}

// prefetched answers where served's results reads say that their planning has ended and their
// fetches have started (server.resultsPrefetched).
func prefetched(served *server) <-chan struct{} {
	planned := make(chan struct{}, 16)
	served.resultsPrefetched = func() { planned <- struct{}{} }
	return planned
}

// wantWithinPool asserts that the calls held filled the pool (full), that no more of the pool's
// calls than it holds were in flight at once, and that no read of reads kept more than its cap in
// flight.
func (r *poolRig) wantWithinPool(t *testing.T, full bool, reads ...poolRead) {
	t.Helper()
	peak := r.github.mostInFlight()
	if !full {
		t.Errorf("the reads kept at most %d calls in flight at once within %s of the one before, want every one of the pool's %d",
			peak, poolHoldBound, resultsCallPoolSize)
	}
	if peak > resultsCallPoolSize {
		t.Errorf("%d of the process's results calls were in flight at once, want at most the pool's %d", peak, resultsCallPoolSize)
	}
	for _, read := range reads {
		if most := r.github.peakOf(read.name); most > resultsReadCallCap {
			t.Errorf("%d calls of %s were in flight at once, want at most its cap of %d", most, read.name, resultsReadCallCap)
		}
	}
}

// TestALoneReadUsesUpToItsCap: one read of forty planned commits, each asked of GitHub by a fetch of
// its own and held there, keeps its cap of them in flight at once (resultsReadCallCap), and no
// more, and answers once they are let go.
func TestALoneReadUsesUpToItsCap(t *testing.T) {
	// Not parallel: its read's fetches, 32 at once, each take a connection of the server's shared
	// pool (store's shared pool) for their statements and the rate-limit ledger's read before each
	// call, which held 36 connections in the pod, more than one slot of the test connection budget
	// (testdb.SlotConnections). A serial test holds every test slot its binary took.
	rig := newPoolRig(t)
	lone := rig.issue(t, "the lone read", "POOLONE", parityRepo, parityBeforeMergeCheck, "k1", 40)
	rig.github.reset()
	rig.github.hold(lone.name)
	answered := rig.start(t, lone)
	_, full := rig.github.awaitHeld(resultsReadCallCap)
	if full {
		testwait.Span(t, poolQuietSpan, poolQuietWhy)
	}
	rig.github.letGo()
	rig.finish(t, lone, "k1", answered)
	if peak := rig.github.peakOf(lone.name); peak != resultsReadCallCap {
		t.Errorf("%d of the lone read's calls were in flight at once, want its cap of %d", peak, resultsReadCallCap)
	}
}

// TestTheProcessKeepsItsResultsCallsUnderItsPool: three reads at once, each of forty planned
// commits whose calls GitHub holds, keep every one of the pool's calls in flight and no more
// (resultsCallPoolSize), each read no more than its cap, and every read answers once the calls are
// let go. The merge bot's gate reader, built on the results server's Deps (NewGateReader), takes
// its calls from the same pool: its ordinary read of an issue whose check names branches, beside
// two results reads, keeps the process inside the pool too.
func TestTheProcessKeepsItsResultsCallsUnderItsPool(t *testing.T) {
	// Not parallel: each row's reads keep the pool's 64 calls in flight, and each call's fetch takes
	// a connection of the server's shared pool (store's shared pool) for its statements and the
	// rate-limit ledger's read, which held 68 connections in the pod for each row, more than one slot
	// of the test connection budget (testdb.SlotConnections). A serial test holds every test slot its
	// binary took, and its rows run one after another, so it holds one row's connections at once.
	t.Run("three results reads", func(t *testing.T) {
		rig := newPoolRig(t)
		reads := []poolRead{
			rig.issue(t, "the first read", "POOLA", parityRepo, parityBeforeMergeCheck, "k1", 40),
			rig.issue(t, "the second read", "POOLB", parityRepo, parityBeforeMergeCheck, "k1", 40),
			rig.issue(t, "the third read", "POOLC", parityRepo, parityBeforeMergeCheck, "k1", 40),
		}
		planned := prefetched(rig.served)
		rig.github.reset()
		answers := make([]<-chan *httptest.ResponseRecorder, len(reads))
		for index, read := range reads {
			rig.github.hold(read.name)
			answers[index] = rig.start(t, read)
		}
		for range reads {
			testwait.Receive(t, "each read's planning to end and its fetches to start", planned)
		}
		_, full := rig.github.awaitHeld(resultsCallPoolSize)
		if full {
			testwait.Span(t, poolQuietSpan, poolQuietWhy)
		}
		rig.github.letGo()
		for index, read := range reads {
			rig.finish(t, read, "k1", answers[index])
		}
		rig.wantWithinPool(t, full, reads...)
	})
	t.Run("the gate reader beside two results reads", func(t *testing.T) {
		rig := newPoolRig(t)
		reads := []poolRead{
			rig.issue(t, "the first read", "POOLA", parityRepo, parityBeforeMergeCheck, "k1", 40),
			rig.issue(t, "the second read", "POOLB", parityRepo, parityBeforeMergeCheck, "k1", 40),
		}
		gated := rig.issue(t, "the gate's ordinary read", "POOLG", parityRepo, poolBranchCheck, "p1", 40)
		writeHead(t, rig.served.deps.Store, parityRepo, 70, headCommit, "open", gated.issue)
		gate := NewGateReader(rig.deps, nil)
		warmDefaultBranch(t, gate.s, parityRepo)
		planned, gatePlanned := prefetched(rig.served), prefetched(gate.s)
		rig.github.reset()
		rig.github.hold(reads[0].name, reads[1].name, gated.name)
		answers := []<-chan *httptest.ResponseRecorder{rig.start(t, reads[0]), rig.start(t, reads[1])}
		gateAnswered := make(chan error, 1)
		go func() {
			_, err := gate.ResultsAt(t.Context(), gated.issue, headCommit, parityRepo, "", 70, mergebot.SnapshotChecks{})
			gateAnswered <- err
		}()
		for range reads {
			testwait.Receive(t, "each results read's planning to end and its fetches to start", planned)
		}
		testwait.Receive(t, "the gate's ordinary read's planning to end and its fetches to start", gatePlanned)
		_, full := rig.github.awaitHeld(resultsCallPoolSize)
		if full {
			testwait.Span(t, poolQuietSpan, poolQuietWhy)
		}
		rig.github.letGo()
		for index, read := range reads {
			rig.finish(t, read, "k1", answers[index])
		}
		if err := testwait.Receive(t, "the gate's answer", gateAnswered); err != nil {
			t.Fatalf("the gate's answer of %s: %v", gated.issue, err)
		}
		rig.wantWithinPool(t, full, append(reads, gated)...)
	})
}

// TestCheckRunReadsTakeTheirCallsFromThePool: two reads hold every one of the pool's calls in their
// comparisons while a third reads the check runs of a check CI proves at ciHeadReadConcurrency open
// heads. Each head's read begins and takes no call while the pool is full, so no more of the
// process's results calls than the pool holds are in flight, and once the calls are let go the
// check-run read takes them and answers each head inside its bound (ciReadDeadline), which the
// server's real clock runs.
func TestCheckRunReadsTakeTheirCallsFromThePool(t *testing.T) {
	// Not parallel: its fillers keep the pool's 64 calls in flight, and each call's fetch takes a
	// connection of the server's shared pool (store's shared pool) for its statements and the
	// rate-limit ledger's read, which held 36 connections in the pod, more than one slot of the test
	// connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
	rig := newPoolRig(t)
	fillers := rig.fillers(t)
	checks := rig.ciIssue(t, "the check-run read", "POOLCI", poolCIHeads)
	// A first read mints the installation's token and reads the runs while the pool is free, so the
	// read below makes no call before its check-run read.
	ciEachHeadSubjectsOf(t, checks.issue, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+checks.issue+"/results", nil, "alice"))
	began := make(chan struct{}, 2*poolCIHeads)
	rig.served.ciReadHold = func(ctx context.Context) (context.Context, context.CancelFunc) {
		began <- struct{}{}
		return rig.served.clock().WithTimeout(ctx, ciReadDeadline)
	}
	rig.github.reset()
	rig.github.hold(fillers[0].name, fillers[1].name)
	_, answers := rig.fill(t, fillers)
	answered := rig.start(t, checks)
	for range 1 + poolCIHeads {
		testwait.Receive(t, "the check-run read and each head's read to begin", began)
	}
	testwait.Span(t, poolQuietSpan, poolQuietWhy)
	rig.github.letGo()
	for index, filler := range fillers {
		rig.finish(t, filler, "k1", answers[index])
	}
	subjects := ciEachHeadSubjectsOf(t, checks.issue, testwait.Receive(t, "the check-run read to answer", answered))
	for _, head := range checks.commits {
		ciEachHeadWants(t, "a head whose read took its call once the pool had one", subjects, head, "yes", "")
	}
	rig.wantWithinPool(t, true, fillers...)
}

// TestAReadWaitsForAFreeCallNotForAnotherRead: two reads of 32 commits each hold every one of the
// pool's calls at GitHub. A third read, whose fetches have started, makes no call while they hold
// them, and its first call starts once any one call ends: GitHub answers one held call of the
// fillers, and the third read's first call reaches GitHub while their other calls stay held.
func TestAReadWaitsForAFreeCallNotForAnotherRead(t *testing.T) {
	// Not parallel: its fillers keep the pool's 64 calls in flight, and each call's fetch takes a
	// connection of the server's shared pool (store's shared pool) for its statements and the
	// rate-limit ledger's read, which held 37 connections in the pod, more than one slot of the test
	// connection budget (testdb.SlotConnections). A serial test holds every test slot its binary took.
	rig := newPoolRig(t)
	fillers := rig.fillers(t)
	third := rig.issue(t, "the third read", "POOLT", parityRepo, parityBeforeMergeCheck, "k1", 8)
	planned := prefetched(rig.served)
	rig.github.reset()
	rig.github.hold(fillers[0].name, fillers[1].name, third.name)
	keys, answers := rig.fill(t, fillers)
	for range fillers {
		testwait.Receive(t, "each filler's planning to end and its fetches to start", planned)
	}
	answered := rig.start(t, third)
	testwait.Receive(t, "the third read's planning to end and its fetches to start", planned)
	testwait.Span(t, poolQuietSpan, poolQuietWhy)
	if made := rig.github.peakOf(third.name); made != 0 {
		rig.github.letGo()
		t.Fatalf("the third read made %d calls while the fillers held every one of the pool's calls, want none", made)
	}
	ended := keys[0]
	rig.github.letGoOf(ended)
	key, came := testwait.Within(rig.github.arrived, poolHoldBound)
	switch {
	case !came:
		t.Errorf("no call reached GitHub within %s of the call of %s ending, want the third read's first", poolHoldBound, rig.github.ownerOf(ended))
	case rig.github.ownerOf(key) != third.name:
		t.Errorf("the call that reached GitHub once one call ended was %s's, want the third read's", rig.github.ownerOf(key))
	default:
		if held := rig.github.inFlightOf(fillers...); held != resultsCallPoolSize-1 {
			t.Errorf("the third read's first call reached GitHub with %d of the fillers' calls in flight, want all but the one that ended, %d",
				held, resultsCallPoolSize-1)
		}
	}
	rig.github.letGo()
	for index, filler := range fillers {
		rig.finish(t, filler, "k1", answers[index])
	}
	rig.finish(t, third, "k1", answered)
}

// TestBranchComparesTakeTheirCallsFromThePool: two reads hold the pool's calls in their comparisons
// at GitHub but one, which GitHub has answered, while other reads, each of whose calls GitHub holds
// too, need more than one call at once of one kind: the compares of a default_branch check with
// more cold branch keys than the cap, on a repository whose default branch is already read; the
// holds compares of two after_merge checks whose commits the branch carries; and the reads of two
// cold default branches. Once the first of those calls reaches GitHub on the one free call, no
// other does, so the calls in flight stay within the pool.
func TestBranchComparesTakeTheirCallsFromThePool(t *testing.T) {
	// Not parallel: each row's fillers keep the pool's 64 calls in flight, and each call's fetch takes
	// a connection of the server's shared pool (store's shared pool) for its statements and the
	// rate-limit ledger's read, which held from 52 to 69 connections in the pod for each row, more
	// than one slot of the test connection budget (testdb.SlotConnections). A serial test holds every
	// test slot its binary took, and its rows run one after another, so it holds one row's
	// connections at once.
	for _, row := range []struct {
		name, check string
		// reads makes the reads the row starts beside the fillers.
		reads func(t *testing.T, rig *poolRig) []poolRead
	}{
		{
			name: "a default_branch check's compares", check: "d1",
			reads: func(t *testing.T, rig *poolRig) []poolRead {
				return []poolRead{rig.issue(t, "the default_branch read", "POOLD", parityRepo, parityDefaultBranchCheck, "d1", 40)}
			},
		},
		{
			name: "after_merge checks' holds compares", check: "m1",
			reads: func(t *testing.T, rig *poolRig) []poolRead {
				var reads []poolRead
				for index, project := range []string{"POOLH", "POOLI"} {
					read := rig.issue(t, "the after_merge read of "+project, project, parityRepo, parityAfterMergeCheck, "m1", 4)
					merge := fmt.Sprintf("%02x%038x", 0xe0+index, 1)
					writeKnownMergeOnBase(t, rig.served.deps.Store, parityRepo, 50+index, fmt.Sprintf("%02x%038x", 0xe0+index, 0), read.issue, "main", merge)
					for _, commit := range read.commits {
						writeBranchAnswer(t, rig.served.deps.Store, parityRepo, "main", commit, true)
					}
					reads = append(reads, read)
				}
				return reads
			},
		},
		{
			name: "reads of cold default branches", check: "d1",
			reads: func(t *testing.T, rig *poolRig) []poolRead {
				var reads []poolRead
				for _, cold := range []struct{ project, repo string }{{"POOLE", "acme/gadgets"}, {"POOLF", "acme/tools"}} {
					read := rig.issue(t, "the default_branch read of "+cold.repo, cold.project, cold.repo, parityDefaultBranchCheck, "d1", 2)
					rig.github.owns(read.name, poolRepositoryKey(cold.repo))
					reads = append(reads, read)
				}
				rig.served.branches = delivery.Branches{}
				warmDefaultBranch(t, rig.served, parityRepo)
				return reads
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPoolRig(t)
			fillers := rig.fillers(t)
			reads := row.reads(t, rig)
			rig.github.reset()
			rig.github.hold(fillers[0].name, fillers[1].name)
			for _, read := range reads {
				rig.github.hold(read.name)
			}
			keys, fillAnswers := rig.fill(t, fillers)
			rig.github.letGoOf(keys[0])
			answers := make([]<-chan *httptest.ResponseRecorder, len(reads))
			for index, read := range reads {
				answers[index] = rig.start(t, read)
			}
			first := testwait.Receive(t, "the first call of the reads beside the fillers", rig.github.arrived)
			if owner := rig.github.ownerOf(first); !slices.ContainsFunc(reads, func(read poolRead) bool { return read.name == owner }) {
				t.Errorf("the first call held after the fillers' was %q's, want one of the reads beside them", owner)
			}
			testwait.Span(t, poolQuietSpan, poolQuietWhy)
			rig.github.letGo()
			for index, filler := range fillers {
				rig.finish(t, filler, "k1", fillAnswers[index])
			}
			for index, read := range reads {
				rig.finish(t, read, row.check, answers[index])
			}
			rig.wantWithinPool(t, true, append(fillers, reads...)...)
		})
	}
}

// TestACheckRunWaitEndsAtItsOwnBound: the pool stays full, every call held by the test, until the
// request has answered. The check-run read of a check CI proves at two open heads begins, and no
// call of it reaches GitHub while the pool is full. Its bound (holdCIReadBounds) then ends as
// ciReadDeadline would: each head's wait for a call ends with it, so each head reads unknown for
// read_failed, naming that deadline, and the request answers without waiting for a call.
func TestACheckRunWaitEndsAtItsOwnBound(t *testing.T) {
	t.Parallel()
	rig := newPoolRig(t)
	checks := rig.ciIssue(t, "the check-run read", "POOLCW", 2)
	// A first read mints the installation's token and reads the runs while the pool is free, so the
	// read below makes no call before its check-run read.
	ciEachHeadSubjectsOf(t, checks.issue, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+checks.issue+"/results", nil, "alice"))
	bounds := holdCIReadBounds(t, rig.served)
	began := make(chan struct{}, 8)
	hold := rig.served.ciReadHold
	rig.served.ciReadHold = func(ctx context.Context) (context.Context, context.CancelFunc) {
		began <- struct{}{}
		return hold(ctx)
	}
	rig.github.reset()
	pool := rig.served.resultsCalls()
	var releases []func()
	giveBack := sync.OnceFunc(func() {
		for _, release := range releases {
			release()
		}
	})
	testcleanup.Add(t, giveBack)
	for range resultsCallPoolSize {
		release, err := pool.take(t.Context())
		if err != nil {
			t.Fatalf("take a call of the pool: %v", err)
		}
		releases = append(releases, release)
	}
	answered := rig.start(t, checks)
	for range 1 + len(checks.commits) {
		testwait.Receive(t, "the check-run read and each head's read to begin", began)
	}
	testwait.Span(t, poolQuietSpan, poolQuietWhy)
	if made := rig.github.peakOf(checks.name); made != 0 {
		t.Errorf("%d of the check-run read's calls reached GitHub while the pool was full, want none", made)
	}
	bounds.expire(t)
	response, came := testwait.Within(answered, poolHoldBound)
	giveBack()
	if !came {
		t.Errorf("the request had not answered %s after its check-run read's bound ended, while the pool stayed full: it waited for a call", poolHoldBound)
		response = testwait.Receive(t, "the read once the pool had calls again", answered)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s: status=%d body=%s", checks.issue, response.Code, response.Body.String())
	}
	subjects := map[string]model.PassStandsSubject{}
	for _, subject := range checkOf(t, decodeBody[issueResults](t, response), "c1").PassStands.Subjects {
		subjects[subject.Basis.Commit] = subject
	}
	for _, head := range checks.commits {
		subject, named := subjects[head]
		if !named || subject.Answer != model.PassStandsUnknown || subject.Reason != model.PassSubjectReasonReadFailed ||
			subject.CI == nil || !strings.Contains(subject.CI.Detail, "no answer within "+ciReadDeadline.String()) {
			t.Errorf("the head at %s reads %+v, want unknown for read_failed, its detail naming no answer within %s", head, subject, ciReadDeadline)
		}
	}
}
