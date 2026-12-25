package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const poolHoldBound = 5 * time.Second

const poolQuietSpan = 500 * time.Millisecond

const poolQuietWhy = "a channel shows the calls it holds, not the calls waiting on it, so a call let past the pool shows itself only " +
	"by a network trip to the stand-in, and network I/O cannot run in a synctest bubble"

const poolCIHeads = ciHeadReadConcurrency

func poolRepositoryKey(repo string) string { return "the repository " + repo }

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

func (g *poolGitHub) owns(read string, keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, key := range keys {
		g.owners[key] = read
	}
}

func (g *poolGitHub) passesAt(sha string, id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[sha] = id
}

func (g *poolGitHub) hold(reads ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, read := range reads {
		g.held[read] = true
	}
}

func (g *poolGitHub) letGo() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key, wait := range g.waiting {
		close(wait)
		delete(g.waiting, key)
	}
	g.held = map[string]bool{}
}

func (g *poolGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.peaks, g.peak = map[string]int{}, g.total
}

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

func (g *poolGitHub) mostInFlight() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

func (g *poolGitHub) peakOf(read string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peaks[read]
}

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
		stagedCI:      true,
	})
	standingResultsClock(served)
	warmDefaultBranch(t, served, parityRepo)
	return &poolRig{handler: handler, served: served, deps: deps, github: github}
}

func warmDefaultBranch(t *testing.T, served *server, repo string) {
	t.Helper()
	if err := delivery.RecordDefaultBranch(t.Context(), served.deps.Store.Pool, repo, "main", served.resultsNow(), "repository_read"); err != nil {
		t.Fatalf("store main as the default branch of %s: %v", repo, err)
	}
}

type poolRead struct {
	name, issue  string
	commits, ids []string
}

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

func (r *poolRig) fillers(t *testing.T) []poolRead {
	t.Helper()
	return []poolRead{
		r.issue(t, "the first filler", "POOLFA", parityRepo, parityBeforeMergeCheck, "k1", resultsReadCallCap),
		r.issue(t, "the second filler", "POOLFB", parityRepo, parityBeforeMergeCheck, "k1", resultsReadCallCap),
	}
}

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

func (r *poolRig) finish(t *testing.T, read poolRead, check string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	response := testwait.Receive(t, "the read of "+read.name+" to answer", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("the read of %s: status=%d body=%s", read.name, response.Code, response.Body.String())
	}
	assertLatencyResults(t, decodeBody[issueResults](t, response), check, read.ids, model.CommitOtherCommit)
}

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

// TestACheckRunWaitEndsAtItsOwnBound: the pool stays full, every call held by the test, until the
// request has answered. The check-run read of a check CI proves at two open heads begins, and no
// call of it reaches GitHub while the pool is full. Its bound (holdCIReadBounds) then ends as
// ciReadDeadline would: each head's wait for a call ends with it, so each head reads unknown for
// read_failed, naming that deadline, and the request answers without waiting for a call.
func TestACheckRunWaitEndsAtItsOwnBound(t *testing.T) {
	t.Parallel()
	rig := newPoolRig(t)
	checks := rig.ciIssue(t, "the check-run read", "POOLCW", 2)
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
