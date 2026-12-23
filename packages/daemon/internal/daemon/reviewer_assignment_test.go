package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The second assignment of the machine-level case: pull request 43 of acme/widgets at its head,
// over its base tip.
const (
	reassignedHead = "a5519e0d00000000000000000000000000000043"
	reassignedBase = "ba5e000000000000000000000000000000000043"
)

// assignedPullsGitHub answers acme/widgets' pull requests 42, 43 and the issue's own pull request.
func assignedPullsGitHub(t *testing.T, head42 string) string {
	return assignedPullsGitHubAt(t, head42, func() string { return ownHead })
}

func assignedPullsGitHubAt(t *testing.T, head42 string, ownTip func() string) string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/42":
			fmt.Fprintf(w, `{"number":42,"state":"open","head":{"ref":"side-review","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/widgets"}}}`, head42, assignedBase)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/43":
			fmt.Fprintf(w, `{"number":43,"head":{"sha":%q},"base":{"sha":%q}}`, reassignedHead, reassignedBase)
		case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", ownPullRequest):
			fmt.Fprintf(w, `{"number":%d,"state":"open","head":{"ref":"legion/CAPTURE-1","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","sha":%q,"repo":{"full_name":"acme/widgets"}}}`, ownPullRequest, ownTip(), ownBase)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// preparedReview is one preparation of a reviewer's commits: the base and head it read.
type preparedReview struct{ base, head string }

// assignedReviewerRig is the reviewer of CAPTURE-1 under a supervisor whose launches and sends read
// the daemon's own record over pool (workflowRuntime.reviewCommits and reviewHead over the store,
// not a stand-in of it), on a fake runtime, with a launch budget of two failures. The machine and
// the record's reads share clock, whose timers fire only when the test fires them: a launch that
// waits is tried again at assignedReviewerProbe (retry).
type assignedReviewerRig struct {
	t          *testing.T
	pool       *store.Pool
	clock      *heldClock
	rt         *fake.Runtime
	conn       *fake.Conn
	token      claim.Token
	supervisor *supervisor
	machine    *supervise.Machine
	mu         sync.Mutex
	prepared   []preparedReview
}

// assignedReviewerProbe is the rig's probe interval, which a launch that waits is tried again at:
// no other timer of the rig's machine is armed for it, so firing it fires that retry alone.
const assignedReviewerProbe = 7 * time.Second

// newAssignedReviewerRig is an assignedReviewerRig whose GitHub is github, its reviewer's claim
// queued.
func newAssignedReviewerRig(t *testing.T, github string) *assignedReviewerRig {
	return newAssignedReviewerRigWithClaims(t, github, false)
}

func newAssignedReviewerRigWithClaims(t *testing.T, github string, persistClaims bool) *assignedReviewerRig {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	rig := &assignedReviewerRig{t: t, pool: isolatedOutboxPool(t), clock: &heldClock{}}
	seedAssignedReview(t, rig.pool)
	w := readRuntime(rig.pool, github, quietLogger())
	w.now = rig.clock.Now
	builder := specs{
		stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits:   w.reviewCommits,
		prepareReview: func(_ context.Context, _ string, _ ghrepo.Repository, _, base, head string) error {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.prepared = append(rig.prepared, preparedReview{base: base, head: head})
			return nil
		},
		reviewGit: "/usr/bin/git",
	}
	ctx := context.Background()
	rig.rt = fake.NewRuntime()
	conns := fake.NewConns()
	var st *store.Store
	var claims supervise.Store = &outboxClaimStore{}
	if persistClaims {
		st = outboxTreeStore(t, rig.pool, "CAPTURE-1")
		claims = st
	}
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	rig.supervisor = sup
	sup.deps = supervise.Deps{
		Runtime: rig.rt, Conns: conns, Store: claims, Specs: builder, Clock: rig.clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: assignedReviewerProbe, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		ReviewHead:     w.reviewHead,
	}
	t.Cleanup(sup.stop)
	if rig.token, err = claim.NewToken("legion", "CAPTURE-1", claim.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if rig.machine, _, err = createPinnedForTest(t, sup, ctx, supervise.Claim{Token: rig.token, Project: "legion", Tree: "CAPTURE-1",
		Issue: "CAPTURE-1", Role: claim.RoleReviewer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatalf("create the reviewer's claim: %v", err)
	}
	rig.conn = fake.NewConn()
	conns.Register(rig.token, rig.conn)
	return rig
}

// handle hands the reviewer's machine each of events and waits for its work to end.
func (rig *assignedReviewerRig) handle(events ...supervise.Event) {
	rig.t.Helper()
	for _, ev := range events {
		_ = rig.machine.Handle(context.Background(), ev)
	}
	testwait.Returns(rig.t, "the machine's decisions in flight to end", rig.machine.Wait)
}

// retry fires the retry of a launch that waits (assignedReviewerProbe) and waits for its work to
// end.
func (rig *assignedReviewerRig) retry() {
	rig.t.Helper()
	if fired := rig.clock.fire(assignedReviewerProbe); fired != 1 {
		rig.t.Fatalf("fired %d retries of the reviewer's launch, want the one it waits on", fired)
	}
	testwait.Returns(rig.t, "the machine's decisions in flight to end", rig.machine.Wait)
}

// ready registers the reviewer's process at the claim's generation and reports it ready.
func (rig *assignedReviewerRig) ready() {
	rig.t.Helper()
	generation := rig.machine.Claim().Generation
	rig.handle(supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses-reviewer",
		SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("review-fixture")},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses-reviewer"})
}

// assign records the architect's assignment of acme/widgets' pull request number at head to the
// reviewer of CAPTURE-1.
func (rig *assignedReviewerRig) assign(number int, head string) {
	rig.t.Helper()
	writeRecords(rig.t, rig.pool, assignReview("CAPTURE-1", number, head))
}

// prepares is each preparation of the reviewer's commits so far.
func (rig *assignedReviewerRig) prepares() []preparedReview {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.prepared)
}

// A reviewer whose issue records no pull request of its own is refused at each launch until its
// claim fails, as a reviewer an architect asked for a side review was. Once its tree's architect
// records the assignment, the claim's retry launches it exactly once, at the assigned head over the
// base GitHub answers for that pull request, and its round is sent to that process. A new
// assignment replaces the old: the next round waits for a process started again at the new head.
func TestAnAssignedReviewerLaunchesOnceAtTheAssignedHead(t *testing.T) {
	t.Parallel()
	rig := newAssignedReviewerRig(t, assignedPullsGitHub(t, assignedHead))

	// Before the architect records an assignment, every launch is refused and the claim fails.
	rig.handle(supervise.RequestSpawn{Claim: rig.token})
	if got := rig.machine.Claim(); got.State != supervise.StateFailed || !strings.Contains(got.LastStartFailure, "no pull request is recorded for CAPTURE-1") {
		t.Fatalf("the reviewer with nothing to review is %s, last refused %q; want failed on the refusal of its launch", got.State, got.LastStartFailure)
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("the reviewer with nothing to review was launched %d times, want none", len(spawns))
	}

	// The architect assigns pull request 42 at its head, and the failed claim is retried.
	rig.assign(42, assignedHead)
	rig.handle(supervise.RequestAskedRetry{Claim: rig.token, By: supervise.SuspendedByController})
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.ReviewHead != assignedHead || spawns[0].Spec.ReviewBase != assignedBase {
		t.Fatalf("the retried reviewer's launches = %+v, want exactly one, reviewing %s..%s", spawns, assignedBase, assignedHead)
	}
	if got := rig.prepares(); !slices.Equal(got, []preparedReview{{base: assignedBase, head: assignedHead}}) {
		t.Fatalf("the reviewer's commits were prepared %+v, want once, %s..%s", got, assignedBase, assignedHead)
	}
	rig.ready()
	rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: "review round one", Phase: phase.Reviewing, Generation: 1})
	rig.handle(supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token})
	if sent := rig.conn.Prompts(); len(sent) != 1 || !strings.Contains(sent[0].Message, "review round one") {
		t.Fatalf("the reviewer launched at the assigned head was sent %+v, want round one", sent)
	}

	// A new assignment replaces the old one: the next round waits for a process at its head.
	rig.assign(43, reassignedHead)
	rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: "review round two", Phase: phase.Reviewing, Generation: 1})
	if sent := rig.conn.Prompts(); len(sent) != 1 {
		t.Fatalf("round two reached the process launched at the first assignment's head: %+v", sent)
	}
	resumes := rig.rt.CallsOf("Resume")
	if len(resumes) != 1 || resumes[0].Spec.ReviewHead != reassignedHead || resumes[0].Spec.ReviewBase != reassignedBase {
		t.Fatalf("the reviewer was started again %+v, want once, reviewing %s..%s", resumes, reassignedBase, reassignedHead)
	}
	rig.ready()
	if sent := rig.conn.Prompts(); len(sent) != 2 || !strings.Contains(sent[1].Message, "review round two") {
		t.Fatalf("the reviewer was sent %+v, want round two once its process at the new head is ready", sent)
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 1 {
		t.Fatalf("the reviewer was launched anew %d times, want once in all", len(spawns))
	}
}

func TestAReviewAssignmentSurvivesLinkingThePullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		unlinkFirst bool
		ownOpen     bool
	}{
		{name: "assign while another issue links the pull request"},
		{name: "unlink before assigning and then relink", unlinkFirst: true},
		{name: "assign while the reviewing issue's own pull request is open", ownOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := assignedPullsGitHub(t, assignedHead)
			rig := newAssignedReviewerRig(t, github)
			if tc.ownOpen {
				seedLinks(t, rig.pool, "CAPTURE-1", nil, record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets",
					Number: ownPullRequest, Branch: "legion/CAPTURE-1", Base: "main", State: record.PullRequestOpen,
					HeadSHA: ownHead, Failing: []string{}, Generation: 1})
			}
			links := []record.PullRequestLink{{Repo: "acme/widgets", Number: 42}}
			seedLinks(t, rig.pool, "CAPTURE-2", links)
			if tc.unlinkFirst {
				seedLinks(t, rig.pool, "CAPTURE-2", nil)
			}

			sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
			grants := credential.New(nil)
			architect := noticeGrant(t, t.Context(), sup, grants, linkedIssue(t, rig.pool, "CAPTURE-1"), claim.RoleArchitect)
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Supervisor: sup, Project: "capture", DispatchProject: "CAPTURE", Pool: rig.pool,
				Record: record.NewStore(), Grants: grants, Tokens: outboxTokens{}, GitHubAPI: github, Log: quietLogger(),
			}).Handler
			body, err := json.Marshal(api.ReviewAssignRequest{
				GrantID: architect, Issue: "CAPTURE-1", Repo: "acme/widgets", PullRequest: 42, Head: assignedHead,
			})
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/legion/v1/reviews/assign", bytes.NewReader(body)))
			if recorder.Code != http.StatusOK {
				t.Fatalf("assign review = %d %s, want 200", recorder.Code, recorder.Body)
			}

			seedLinks(t, rig.pool, "CAPTURE-1", links)
			rig.handle(supervise.RequestSpawn{Claim: rig.token})
			spawns := rig.rt.CallsOf("Spawn")
			if len(spawns) != 1 || spawns[0].Spec.ReviewHead != assignedHead || spawns[0].Spec.ReviewBase != assignedBase {
				t.Fatalf("reviewer's launches = %+v, want one for %s..%s; last launch failure: %q",
					spawns, assignedBase, assignedHead, rig.machine.Claim().LastStartFailure)
			}
		})
	}
}

// A pull request an architect assigned that GitHub answers at another head waits for the
// architect's new assignment, charging nothing: nothing updates an assignment, but the architect
// assigns the head GitHub answers (assign_review), and the wait's next try reads that assignment
// and launches the reviewer once, at that head, over the base GitHub answers for it.
func TestAnAssignedReviewerWhosePullRequestMovedWaitsForANewAssignment(t *testing.T) {
	t.Parallel()
	rig := newAssignedReviewerRig(t, assignedPullsGitHub(t, assignedMovedHead))
	rig.assign(42, assignedHead)
	rig.handle(supervise.RequestSpawn{Claim: rig.token})
	got := rig.machine.Claim()
	if got.State != supervise.StateLaunching || got.Budgets.LaunchFailures != 0 || !strings.Contains(got.LastStartFailure, assignedMovedHead) {
		t.Fatalf("the reviewer whose assigned pull request moved is %s after %d charged launches, last refused %q; want launching, charged nothing, waiting on GitHub's head %s",
			got.State, got.Budgets.LaunchFailures, got.LastStartFailure, assignedMovedHead)
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("the reviewer whose assigned pull request moved was launched %+v while it waits, want never", spawns)
	}

	// The architect assigns the head GitHub answers, and the wait's next try launches there.
	rig.assign(42, assignedMovedHead)
	rig.retry()
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.ReviewHead != assignedMovedHead || spawns[0].Spec.ReviewBase != assignedBase {
		t.Fatalf("the reviewer's launches after the new assignment = %+v, want exactly one, reviewing %s..%s", spawns, assignedBase, assignedMovedHead)
	}
	if got := rig.machine.Claim(); got.Budgets.LaunchFailures != 0 {
		t.Errorf("the reviewer launched after its wait was charged %d failed launches, want none", got.Budgets.LaunchFailures)
	}
	if got := rig.prepares(); !slices.Equal(got, []preparedReview{{base: assignedBase, head: assignedMovedHead}}) {
		t.Fatalf("the reviewer's commits were prepared %+v, want once, %s..%s", got, assignedBase, assignedMovedHead)
	}
}

// The wait for a new assignment has the bound of a first message's keep (firstMessageKeepBound),
// measured from when the launch was raised (supervise.Claim.OwedStartSince): a try a minute inside
// it still waits, charging nothing, and the first try past it is refused and charged, so the claim
// fails once its launch budget runs out, under the moved head's own cause
// (supervise.CauseAssignedHeadMoved), the one failure the assignment route retries. Its failure,
// which the architect's notice of it carries, names the head GitHub answers, the head assigned and
// the whole fix: assign that head again (assign_review), which retries the reviewer's claim (api's
// reviewAssign). Nothing is launched at either head until the fix is made, and then the retry the
// assignment route makes (the launch window forgotten, then the workflow's retry) launches once at
// the new head.
func TestAnAssignedReviewerWhosePullRequestMovedFailsAtTheKeepsBound(t *testing.T) {
	t.Parallel()
	rig := newAssignedReviewerRig(t, assignedPullsGitHub(t, assignedMovedHead))
	rig.assign(42, assignedHead)
	rig.handle(supervise.RequestSpawn{Claim: rig.token})
	raised := rig.machine.Claim().OwedStartSince()
	if got := rig.machine.Claim(); got.State != supervise.StateLaunching || raised.IsZero() {
		t.Fatalf("setup: the reviewer whose assigned pull request moved is %s, raised at %s, last refused %q; want launching on a raised launch",
			got.State, raised, got.LastStartFailure)
	}

	rig.clock.advance(raised.Add(firstMessageKeepBound - time.Minute).Sub(time.Now()))
	rig.retry()
	if got := rig.machine.Claim(); got.State != supervise.StateLaunching || got.Budgets.LaunchFailures != 0 {
		t.Fatalf("a minute inside the bound the reviewer is %s after %d charged launches, last refused %q; want launching, charged nothing",
			got.State, got.Budgets.LaunchFailures, got.LastStartFailure)
	}

	rig.clock.advance(2 * time.Minute)
	rig.retry()
	got := rig.machine.Claim()
	if got.State != supervise.StateFailed {
		t.Fatalf("past the bound the reviewer is %s, last refused %q; want failed once its launch budget ran out", got.State, got.LastStartFailure)
	}
	if got.FailureCause != supervise.CauseAssignedHeadMoved || got.Budgets.LaunchFailures != 2 {
		t.Errorf("the reviewer failed with cause %q after %d charged launches, want %q after 2: the cause the assignment route retries",
			got.FailureCause, got.Budgets.LaunchFailures, supervise.CauseAssignedHeadMoved)
	}
	for _, said := range []string{"launch failures ran out", assignedMovedHead, assignedHead, "assign_review",
		reviewround.MovedHeadFix} {
		if !strings.Contains(got.Failure, said) {
			t.Errorf("the reviewer's failure %q does not say %q", got.Failure, said)
		}
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("the reviewer whose assigned pull request moved was launched %+v, want never", spawns)
	}

	// The fix the failure names: the architect assigns the head GitHub answers, and the route's
	// retry of the failed reviewer launches it once, there.
	rig.assign(42, assignedMovedHead)
	if err := rig.machine.ForgetLaunchFailures(context.Background(), "legion-CAPTURE-1-architect"); err != nil {
		t.Fatalf("forget the reviewer's failed launches: %v", err)
	}
	rig.handle(supervise.RequestRetry{Claim: rig.token})
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 1 || spawns[0].Spec.ReviewHead != assignedMovedHead {
		t.Fatalf("the retry after the new assignment launched %+v, want once at %s", spawns, assignedMovedHead)
	}
}

func TestSubmittingAnAssignedReviewReturnsTheReviewerToItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	testReviewAssignmentReturnsToOwnPullRequest(t, false)
}

func TestReplacingAnAbandonedSideReviewReturnsToOwnPullRequestTracking(t *testing.T) {
	t.Parallel()
	testReviewAssignmentReturnsToOwnPullRequest(t, true)
}

func testReviewAssignmentReturnsToOwnPullRequest(t *testing.T, replace bool) {
	t.Helper()
	const issue, repo = "CAPTURE-1", "acme/widgets"
	const pushedOwnHead = "0b0e000000000000000000000000000000000002"
	var ownMoved atomic.Bool
	pulls := assignedPullsGitHubAt(t, assignedHead, func() string {
		if ownMoved.Load() {
			return pushedOwnHead
		}
		return ownHead
	})
	rig := newAssignedReviewerRigWithClaims(t, pulls, true)
	own := record.PullRequest{Issue: issue, Repo: repo, Number: ownPullRequest, Branch: "legion/CAPTURE-1",
		Base: "main", State: record.PullRequestOpen, HeadSHA: ownHead, Failing: []string{}, Generation: 1}
	seedLinks(t, rig.pool, issue, nil, own)
	if !replace {
		writeRecords(t, rig.pool, assignReviewBeside(issue, 42, assignedHead, ownPullRequest))
	}

	var reviews githubReviews
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !reviews.serve(w, r) {
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	grants := credential.New(nil)
	post := func(handler http.Handler, path string, request any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(body)))
		return out
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: rig.supervisor, Project: "legion", DispatchProject: "CAPTURE", Pool: rig.pool,
		Record: record.NewStore(), Grants: grants, Tokens: &workflowTokenRecorder{}, GitHubAPI: github.URL, Log: quietLogger(),
	}).Handler
	submit := func(req api.ReviewSubmitRequest) api.ReviewSubmitResponse {
		t.Helper()
		grant, err := grants.Mint(rig.machine.Claim())
		if err != nil {
			t.Fatal(err)
		}
		req.GrantID = grant.ID
		out := post(handler, "/legion/v1/reviews/submit", req)
		if out.Code != http.StatusOK {
			t.Fatalf("submit review at head %q for target %+v = %d %s, want 200", req.Head, req.PullRequest, out.Code, out.Body)
		}
		var answer api.ReviewSubmitResponse
		if err := json.Unmarshal(out.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}

	rig.handle(supervise.RequestSpawn{Claim: rig.token})
	rig.ready()
	head, number := assignedHead, 42
	if replace {
		head, number = ownHead, ownPullRequest
	}
	if got := rig.machine.Claim().ReviewLaunchHead; got != head {
		t.Fatalf("the reviewer initially launched at %s, want %s", got, head)
	}
	resumes := 0
	deliver := func(task string) {
		rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: task, Phase: phase.Reviewing, Generation: 1})
		if count := len(rig.rt.CallsOf("Resume")); count > resumes {
			rig.ready()
			resumes = count
		}
	}
	var earlier api.ReviewSubmitResponse
	if replace {
		deliver("approve the issue's own pull request")
		rig.handle(supervise.StreamTurnStart{Claim: rig.token})
		earlier = submit(api.ReviewSubmitRequest{Event: record.ReviewApprove, Head: rig.machine.Claim().ReviewLaunchHead})
		if earlier.Head != ownHead || earlier.ReviewID == 0 {
			t.Fatalf("the earlier own review = %+v, want a review ID at %s", earlier, ownHead)
		}
		rig.handle(supervise.StreamTurnEnd{Claim: rig.token})
		writeRecords(t, rig.pool, assignReviewBeside(issue, 42, assignedHead, ownPullRequest))
		deliver("review the side pull request")
		if got := rig.machine.Claim().ReviewLaunchHead; got != assignedHead {
			t.Fatalf("the side review launched at %s, want %s", got, assignedHead)
		}
		rig.handle(supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token})

		sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
		architect := noticeGrant(t, t.Context(), sup, grants, linkedIssue(t, rig.pool, issue), claim.RoleArchitect)
		assigner := api.NewServer("127.0.0.1", 0, api.Options{
			Supervisor: sup, Project: "capture", DispatchProject: "CAPTURE", Pool: rig.pool,
			Record: record.NewStore(), Grants: grants, Tokens: outboxTokens{}, GitHubAPI: pulls, Log: quietLogger(),
		}).Handler
		req := api.ReviewAssignRequest{GrantID: architect, Issue: issue, Repo: repo, PullRequest: ownPullRequest, Head: ownHead}
		if out := post(assigner, "/legion/v1/reviews/assign", req); out.Code != http.StatusOK {
			t.Fatalf("replace the abandoned side assignment = %d %s, want 200", out.Code, out.Body)
		}
	}
	deliver("review the assigned pull request")
	if got := rig.machine.Claim().ReviewLaunchHead; got != head {
		t.Fatalf("assigned review launches at %s, want %s", got, head)
	}
	rig.handle(supervise.StreamTurnStart{Claim: rig.token})
	review := api.ReviewSubmitRequest{Event: record.ReviewComment, Body: "I reviewed the assigned pull request."}
	if replace {
		// Re-use the earlier approval, with only the tool-provided launch head.
		review = api.ReviewSubmitRequest{Event: record.ReviewApprove, Head: rig.machine.Claim().ReviewLaunchHead}
	} else {
		review.PullRequest = &api.ReviewPullRequest{Repo: repo, Number: number}
	}
	if got := submit(review); got.Head != head || got.ReviewID == 0 {
		t.Fatalf("assigned review = %+v, want a review ID at %s", got, head)
	} else if replace && got != earlier {
		t.Fatalf("the replacement returned %+v, want the earlier approval %+v", got, earlier)
	} else if retried := submit(review); retried != got {
		t.Fatalf("retried assigned review = %+v, want the original review %+v", retried, got)
	}
	wantHead := ownHead
	if replace {
		ownMoved.Store(true)
		own.HeadSHA = pushedOwnHead
		seedLinks(t, rig.pool, issue, nil, own)
		wantHead = pushedOwnHead
	}
	rig.handle(supervise.StreamTurnEnd{Claim: rig.token})
	deliver("review the issue's own pull request")
	// The tool sends LEGION_REVIEW_HEAD with its unnamed request.
	got := submit(api.ReviewSubmitRequest{Event: record.ReviewComment, Body: "I reviewed the issue's pull request.",
		Head: rig.machine.Claim().ReviewLaunchHead})
	if got.Head != wantHead || got.ReviewID == 0 {
		t.Fatalf("unnamed review = %+v, want a review ID at %s", got, wantHead)
	}
	if calls := rig.rt.CallsOf("Resume"); len(calls) == 0 || calls[len(calls)-1].Spec.ReviewHead != wantHead {
		t.Fatalf("reviewer resumes = %+v, want the last at the issue's head %s", calls, wantHead)
	}
}
