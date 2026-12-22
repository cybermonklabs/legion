package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// headSHA is the head of pull request #42, the commit a completion of LEGION-208 reports unless a
// test names another.
const headSHA = "c0de0000000000000000000000000000000000ff"

// pushedSHA is a head pushed to legion/LEGION-208 after headSHA, where a test has the pull
// request and a completion stand at two commits.
const pushedSHA = "b0de0000000000000000000000000000000000ee"

// handoffTokens leases each App a token of its own for each owner, so a test can tell which App's
// token, minted for which owner, reached GitHub.
type handoffTokens struct{}

func (handoffTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(role) + "-token-for-" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t handoffTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease := appauth.Lease{Token: string(role) + "-token-for-" + owner + "-read", ExpiresAt: time.Now().Add(time.Hour)}
	return lease, nil
}

// InstalledOwners is the owner accounts each App is installed on, which the controller's gh
// bundle reads at every build (appauth.OwnerInstallations): the two accounts these harnesses'
// project serves repositories under.
func (handoffTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

// handoffGitHub is GitHub's REST API for one repository, acme/widgets unless a test names another
// (repo). It serves numbered detail and the list of open pull requests, with a fork's pull request
// #43 first when fork is set. The list is a control for requests that must use detail or read
// nothing. A test can change what the server returns between calls.
type handoffGitHub struct {
	url  string
	mu   sync.Mutex
	repo string
	// fail is the status GitHub answers every route under the given path prefix with instead of
	// its answer: GitHub's trouble.
	fail map[string]int
	// pull request #42, on legion/LEGION-208: its head, its mergeable_state, its state, whether it
	// is merged, and its updated_at. pullFiles is the JSON array GitHub answers for the pull
	// request's changed files.
	pullHead       string
	pullHeadRepo   string
	mergeableState string
	pullState      string
	merged         bool
	pullUpdatedAt  time.Time
	pullFiles      string
	// fork is whether the list also holds #43, whose head is legion/LEGION-208 of a fork the
	// repository's owner made of it (<owner>/widgets-fork), listed first.
	fork    bool
	bearers []string
	// served holds repository-relative paths, or full paths for requests to another repository.
	served []string
	// beforeDetail runs after the route has chosen #42, before it receives GitHub's answer.
	beforeDetail func(context.Context) error
}

func newHandoffGitHub(t *testing.T) *handoffGitHub {
	t.Helper()
	g := &handoffGitHub{
		fail: map[string]int{}, repo: "acme/widgets",
		pullFiles: `[{"filename":"src/main.go"}]`,
		pullHead:  headSHA, mergeableState: "clean", pullState: "open", pullUpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC),
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.bearers = append(g.bearers, r.Header.Get("Authorization"))
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+g.repo+"/")
		if !ok {
			g.served = append(g.served, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		g.served = append(g.served, path)
		for prefix, status := range g.fail {
			if strings.HasPrefix(path, prefix) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
				return
			}
		}
		switch path {
		case "pulls/42":
			if g.beforeDetail != nil {
				if err := g.beforeDetail(r.Context()); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			headRepo := g.pullHeadRepo
			if headRepo == "" {
				headRepo = g.repo
			}
			_, _ = fmt.Fprintf(w, `{"number":42,"head":{"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"mergeable_state":%q,"state":%q,"merged":%t,"updated_at":%q}`,
				g.pullHead, headRepo, g.repo, g.mergeableState, g.pullState, g.merged, g.pullUpdatedAt.Format(time.RFC3339))
		case "pulls":
			owner, _, _ := strings.Cut(g.repo, "/")
			var listed []string
			if g.fork {
				listed = append(listed, fmt.Sprintf(`{"number":43,"state":"open","html_url":"https://github.com/%s/pull/43","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, forkHeadSHA, owner+"/widgets-fork", g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			if g.pullState == "open" {
				listed = append(listed, fmt.Sprintf(`{"number":42,"state":"open","html_url":"https://github.com/%s/pull/42","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, g.pullHead, g.repo, g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(listed, ","))
		case "pulls/42/files":
			_, _ = io.WriteString(w, g.pullFiles)
		default:
			http.NotFound(w, r)
		}
	}})
	return g
}

// set changes what the fake serves, under its lock.
func (g *handoffGitHub) set(change func(g *handoffGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

// serves returns every path GitHub was asked for.
func (g *handoffGitHub) serves() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.served...)
}

// newHandoffHarness serves the daemon's routes over a real Postgres, reading GitHub at github as
// the implement App for the implementer's completion, with facts recording every
// fact the routes apply, refused as refusal says, and every call of the completion route's hook.
// The issue's repository is acme/widgets, so a read minted for anyone but acme shows.
func newHandoffHarness(t *testing.T, github *handoffGitHub, grants *credential.Grants, refusal *intake.Refusal) (*harness, *factRecorder) {
	t.Helper()
	return newHandoffHarnessWith(t, github, grants, refusal, nil)
}

// newHandoffHarnessWith is newHandoffHarness with adjust, where it is not nil, changing the
// server's Options before the server is built.
func newHandoffHarnessWith(t *testing.T, github *handoffGitHub, grants *credential.Grants, refusal *intake.Refusal, adjust func(*Options)) (*harness, *factRecorder) {
	t.Helper()
	h := newHarness(t)
	if grants == nil {
		grants = credential.New(nil)
	}
	facts := &factRecorder{refusal: refusal}
	h.handoffs = &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: grants, Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: h.handoffs, PluginRelaunchable: true,
		Tokens: handoffTokens{}, GitHubAPI: github.url, HandoffCompleted: facts.completed,
	}
	if adjust != nil {
		adjust(&opts)
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h, facts
}

// report is the handoff report of phase word that c's completion carries, one JSON object naming
// the word, the attempt and c's session, so two attempts carry two reports.
func (c liveClaim) report(word string, attempt int) string {
	return fmt.Sprintf(`{"phase":%q,"attempt":%d,"session":%q}`, word, attempt, c.session)
}

// writtenRecord is the handoff record the daemon wrote through the harness's Dispatch for the
// report body, and fails the test where it wrote none.
func (h *harness) writtenRecord(body string) dispatch.Handoff {
	h.t.Helper()
	for _, written := range h.handoffs.written {
		if written.body == body {
			return written.record
		}
	}
	h.t.Fatalf("the daemon wrote no handoff record of %s; it wrote %+v", body, h.handoffs.written)
	return dispatch.Handoff{}
}

// newWorkflowHandoffHarness is newHandoffHarness with the workflow deciding every fact the routes
// apply, a completion through the workflow core's runner over the same engine (Options.Completions),
// so a completion moves the issue and writes its records as the daemon does, and with the server's
// log written to logs. Each of adjust changes the server's Options before the server is built:
// another handler beside the workflow, or a seam ahead of the workflow core's runner.
func newWorkflowHandoffHarness(t *testing.T, github *handoffGitHub, logs io.Writer, adjust ...func(*Options)) *harness {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := handoffEngine()
	h.handoffs = &statusRecorder{}
	opts := Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Dispatch: h.handoffs, Log: slog.New(slog.NewTextHandler(logs, nil)),
		Tokens: handoffTokens{}, GitHubAPI: github.url, Completions: workflowCompletions(h, records, engine),
	}
	for _, change := range adjust {
		change(&opts)
	}
	h.completions = opts.Completions
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	return h
}

// handoffEngine is the workflow newWorkflowHandoffHarness decides facts with, for a test that
// applies a fact no route of the harness carries, such as a pull request's webhook. It raises its
// pull request events to the workflow core in the fact's transaction (workflowtest.Core), as the
// daemon's engine raises them, so such a fact moves a completion the core holds for its pull
// request.
func handoffEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
}

// seedIssueAt records key as a root at the given phase, on acme/widgets, which is where the handoff
// route reads the phase a completion finishes.
func seedIssueAt(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	seedIssueOn(t, h, key, at, "acme/widgets")
}

// seedIssueOn records key as a root at the given phase on repo, the repository its record names
// (recordtest.SeedAt).
func seedIssueOn(t *testing.T, h *harness, key string, at phase.Phase, repo string) {
	t.Helper()
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: testProject, Title: key, Generation: 1, Status: "in_progress",
	}, at)
}

// seedPullRequest records acme/widgets#42 as key's open pull request at head.
func seedPullRequest(t *testing.T, h *harness, key, head string) {
	t.Helper()
	seedPullRequestAt(t, h, key, head, time.Time{})
}

// seedPullRequestAt records acme/widgets#42 as key's open pull request at head, at the pull
// request's updated_at at.
func seedPullRequestAt(t *testing.T, h *harness, key, head string, at time.Time) {
	t.Helper()
	seedNumberedHandoffPull(t, h, record.PullRequest{
		State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: head, HeadUpdatedAt: at,
	})
}

func seedNumberedHandoffPull(t *testing.T, h *harness, pull record.PullRequest) {
	t.Helper()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, pull)
	}); err != nil {
		t.Fatalf("seed the pull request of %s: %v", pull.Issue, err)
	}
}

// seedReviewDecision records decision as key's review round's decision, on its reviewer's row: an
// approval names the head the round approved, and nil is a round that recorded none.
func seedReviewDecision(t *testing.T, h *harness, key string, decision *record.ReviewDecision) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "reviewer-claim", Decision: decision})
	})
	if err != nil {
		t.Fatalf("seed the review decision of %s: %v", key, err)
	}
}

// seedApproval records key's review round as approving head.
func seedApproval(t *testing.T, h *harness, key, head string) {
	t.Helper()
	seedReviewDecision(t, h, key, &record.ReviewDecision{State: "approved", Head: head})
}

// complete posts req to the completion route.
func (h *harness) complete(req HandoffCompleteRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", req, nil)
}

// completeRaw posts to the completion route the body `{"grantId":<grant>,"verdict":""<members>}`,
// written by hand: members, which start with a comma, are what HandoffCompleteRequest cannot write,
// a member null or written twice.
func (h *harness) completeRaw(grant, members string) *httptest.ResponseRecorder {
	h.t.Helper()
	encoded, err := json.Marshal(grant)
	if err != nil {
		h.t.Fatalf("encode the grant: %v", err)
	}
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", fmt.Sprintf(`{"grantId":%s,"verdict":""%s}`, encoded, members), nil)
}

// refused holds a response to the status and the stable code of a coded refusal, a Failure that
// carries a sentence beside its code, and returns that sentence.
func refused(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var failure Failure
	decodeInto(t, recorder, &failure)
	if failure.Code != code || failure.Error == "" {
		t.Fatalf("failure = %+v, want code %s and a sentence", failure, code)
	}
	return failure.Error
}

// refusedSaying is refused with the refusal's sentence held to message, whole.
func refusedSaying(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	if got := refused(t, recorder, status, code); got != message {
		t.Fatalf("the %s refusal says %q, want %q", code, got, message)
	}
}

// completion asserts recorder is an accepted completion and returns its answer.
func completion(t *testing.T, recorder *httptest.ResponseRecorder) HandoffCompleteResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("handoff = %d: %s", recorder.Code, recorder.Body)
	}
	var response HandoffCompleteResponse
	decodeInto(t, recorder, &response)
	return response
}

// lastCompletion is the newest completion facts recorded.
func lastCompletion(t *testing.T, facts *factRecorder) intake.HandoffComplete {
	t.Helper()
	recorded := facts.recorded()
	if len(recorded) == 0 {
		t.Fatal("no fact reached the intake")
	}
	fact, ok := recorded[len(recorded)-1].(intake.HandoffComplete)
	if !ok {
		t.Fatalf("the fact recorded is %T, want a completion", recorded[len(recorded)-1])
	}
	return fact
}

// handoffRecord is where key stands in the workflow's records: its phase, its implementer's phase
// row (nil while none is recorded) and its pull request record (nil while none is recorded).
func handoffRecord(t *testing.T, h *harness, key string) (phase.Phase, *record.PhaseRow, *record.PullRequest) {
	t.Helper()
	var at phase.Phase
	var pr *record.PullRequest
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(context.Background(), tx, key)
		if err != nil {
			return err
		}
		at = issue.Phase
		pr, err = records.PullRequestOnBranch(context.Background(), tx, key, claim.IssueBranch(key))
		return err
	}); err != nil {
		t.Fatalf("read the records of %s: %v", key, err)
	}
	return at, phaseRowOf(t, h, key, claim.RoleImplementer), pr
}

// phaseRowOf is role's phases row on key, nil while none is recorded.
func phaseRowOf(t *testing.T, h *harness, key string, role claim.Role) *record.PhaseRow {
	t.Helper()
	var found *record.PhaseRow
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(context.Background(), tx, key)
		for _, row := range rows {
			if row.Role == role {
				found = &row
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the phases of %s: %v", key, err)
	}
	return found
}

// The request still reports a commit and a handoff, not a pull request number. If the task has a
// recorded number, the route can check it even if GitHub's detail does not name a head branch.
func TestHandoffCompleteReadsTheRecordedPullRequestByNumber(t *testing.T) {
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 2)

	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Report: written}), http.StatusBadRequest, "MISSING_FIELD"); message != "commit is required" {
		t.Fatalf("a completion naming no commit was refused with %q; want the field named", message)
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("GitHub was asked for %v for a completion refused for its fields, want nothing", served)
	}
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA}), http.StatusBadRequest, "HANDOFF_REPORT_REQUIRED")
	if !strings.Contains(message, "its implement handoff report as one JSON object in report") || strings.Contains(message, "handoff-write") {
		t.Fatalf("a completion carrying no report was refused with %q; want it told to carry its report", message)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))
	at, row, pr := handoffRecord(t, h, "LEGION-208")
	if at != phase.Testing {
		t.Fatalf("after the completion LEGION-208 is in %s, want testing", at)
	}
	if row == nil || row.HandoffCommit != headSHA || row.HandoffRecord != h.writtenRecord(written).ID || row.HandoffVersion != 1 || row.HandoffReport != written ||
		row.HandoffSession != implementer.session || row.Summary != "implemented" {
		t.Fatalf("implementer row = %+v, want the completion naming the record of %s, version 1, at the commit it reported, %s", row, written, headSHA)
	}
	if pr == nil || pr.State != record.PullRequestOpen || pr.Number != 42 || pr.Repo != "acme/widgets" || pr.Branch != "legion/LEGION-208" || pr.HeadSHA != headSHA {
		t.Fatalf("pull request record = %+v, want acme/widgets#42 open on legion/LEGION-208 at %s", pr, headSHA)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if !slices.Equal(github.served, []string{"pulls/42"}) || !slices.Equal(github.bearers, []string{"Bearer implement-token-for-acme"}) {
		t.Fatalf("GitHub served %v with bearers %v, want only pull request #42 as the implement App for acme", github.served, github.bearers)
	}
}

func TestAStartAfterAReturnRecordsTheHeadTheFixPushed(t *testing.T) {
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	applyEntryFact(t, h, handoffEngine(), "opened-42", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Base: "main",
		HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt,
	})
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	checkStart := func(wantHead string, wantEntry int64) {
		t.Helper()
		run := entryRunOf(t, h, key, claim.RoleTester)
		if run.Mark != record.RunOpen || run.Entry.Entry != wantEntry {
			t.Fatalf("tester run = %+v, want open entry %d", run, wantEntry)
		}
		if run.StartCommit != wantHead {
			t.Errorf("tester entry %d start_commit = %q, want %q", wantEntry, run.StartCommit, wantHead)
		}
		for _, payload := range stepRecordPayloads(t, h, key) {
			var written record.StepRecord
			if err := json.Unmarshal([]byte(payload), &written); err != nil {
				t.Fatalf("read Dispatch step record: %v", err)
			}
			if written.ID == run.Kept.ID && written.StartedAt != nil && written.EndedAt == nil {
				if written.StartCommit == nil || *written.StartCommit != wantHead {
					t.Errorf("Dispatch tester entry %d start record = %s, want start commit %q", wantEntry, payload, wantHead)
				}
				return
			}
		}
		t.Fatalf("Dispatch has no start record for tester entry %d (%s)", wantEntry, run.Kept.ID)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
		Commit: headSHA, Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	firstEntry := takeStart(t, h, tester.token, key, claim.RoleTester)
	checkStart(headSHA, firstEntry)

	applyEntryFact(t, h, handoffEngine(), "tester-return", intake.BackwardMove{
		Issue: key, Requester: claim.RoleTester, To: phase.Implementing, Reason: "The fix does not cover the empty list",
	})
	assertIssuePhase(t, h, phase.Implementing)
	takeStart(t, h, implementer.token, key, claim.RoleImplementer)
	if _, _, pr := handoffRecord(t, h, key); pr == nil || pr.Number != 42 || pr.HeadSHA != headSHA {
		t.Fatalf("before the second completion, want the old head on #42, got %+v", pr)
	}
	// GitHub has the corrected head, but its push and synchronize have not reached the daemon.
	github.set(func(g *handoffGitHub) {
		g.pullHead = pushedSHA
		g.pullUpdatedAt = g.pullUpdatedAt.Add(time.Second)
	})
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "covered the empty list",
		Commit: pushedSHA, Report: implementer.report("implement", 2)}))
	assertIssuePhase(t, h, phase.Testing)
	checkStart(pushedSHA, firstEntry+1)
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42", "pulls/42"}) {
		t.Errorf("GitHub served %v, want one numbered detail for each completion", served)
	}
}

func TestACompletionWaitsWhenItsConfirmedHeadCouldNotBeRecorded(t *testing.T) {
	t.Run("late webhook changes the record clock", func(t *testing.T) {
		testCompletionWaitsForConfirmedHead(t, false)
	})
	t.Run("a prior delivery already reached the confirmed head", func(t *testing.T) {
		testCompletionWaitsForConfirmedHead(t, true)
	})
}

func testCompletionWaitsForConfirmedHead(t *testing.T, earlierWebhook bool) {
	t.Helper()
	const key = "LEGION-208"
	const intermediate = "a0de0000000000000000000000000000000000dd"
	heldHead := headSHA
	if earlierWebhook {
		heldHead = intermediate
	}
	github := newHandoffGitHub(t)
	before := github.pullUpdatedAt
	after := before.Add(time.Second)
	github.set(func(g *handoffGitHub) {
		g.pullHead, g.pullUpdatedAt = pushedSHA, after
	})
	engine := handoffEngine()
	var h *harness
	h = newWorkflowHandoffHarness(t, github, io.Discard, func(opts *Options) {
		if earlierWebhook {
			opts.Dispatch = beforeHandoffWrite{Client: opts.Dispatch, before: func(ctx context.Context) error {
				_, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "delayed-intermediate-head", intake.PullRequestSynchronized{
					Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Before: headSHA, HeadSHA: intermediate, UpdatedAt: after,
				}, engine)
				return err
			}}
		}
	})
	github.set(func(g *handoffGitHub) {
		g.beforeDetail = func(ctx context.Context) error {
			// The completion has read the stored PR. The delayed webhook advances its clock
			// before the numbered detail can reach the route and be applied.
			_, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "delayed-old-head", intake.PullRequestSynchronized{
				Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: headSHA, UpdatedAt: after,
			}, engine)
			return err
		}
	})
	seedIssueAt(t, h, key, phase.Implementing)
	seedPullRequestAt(t, h, key, headSHA, before)
	if earlierWebhook {
		for _, observation := range []struct{ id, from, to string }{
			{"earlier-confirmed-head", headSHA, pushedSHA},
			{"move-after-the-earlier-read", pushedSHA, intermediate},
		} {
			applyEntryFact(t, h, engine, observation.id, intake.PullRequestSynchronized{
				Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Before: observation.from, HeadSHA: observation.to, UpdatedAt: after,
			})
		}
	}
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "fixed",
		Commit: pushedSHA, Report: implementer.report("implement", 1)}))
	at, row, pr := handoffRecord(t, h, key)
	if pr == nil || pr.HeadSHA != heldHead || !pr.HeadUpdatedAt.Equal(after) {
		t.Fatalf("the stale read must leave the intervening webhook's head and clock, got %+v", pr)
	}
	if at != phase.Implementing || row == nil || row.HandoffCommit != pushedSHA {
		t.Fatalf("want the accepted completion held in implementing at %s, got phase %s and report %+v", pushedSHA, at, row)
	}
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42"}) {
		t.Errorf("GitHub served %v, want the detail that raced the webhook", served)
	}

	applyEntryFact(t, h, engine, "corrected-head", intake.PullRequestSynchronized{
		Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: pushedSHA, UpdatedAt: after,
	})
	assertIssuePhase(t, h, phase.Testing)
	if run := entryRunOf(t, h, key, claim.RoleTester); run.StartCommit != pushedSHA {
		t.Errorf("tester start commit after synchronization = %q, want %q", run.StartCommit, pushedSHA)
	}
}

type beforeHandoffWrite struct {
	dispatch.Client
	before func(context.Context) error
}

func (d beforeHandoffWrite) WriteHandoff(ctx context.Context, write dispatch.HandoffWrite) (dispatch.Handoff, error) {
	if err := d.before(ctx); err != nil {
		return dispatch.Handoff{}, err
	}
	return d.Client.WriteHandoff(ctx, write)
}

func TestTheWebhookReleasesACompletionAfterItsReadSawTheSameHead(t *testing.T) {
	for _, tc := range []struct {
		name, recordedHead string
		webhookDelivered   bool
		repeatsEdge        bool
	}{
		{name: "read synchronizes existing pull request", recordedHead: headSHA},
		{name: "record already holds confirmed head", recordedHead: pushedSHA},
		{name: "opened webhook arrives before the report is written"},
		{name: "confirmed head already delivered", recordedHead: headSHA, webhookDelivered: true},
		{name: "two deliveries of the same move in one second", recordedHead: headSHA, webhookDelivered: true, repeatsEdge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testWebhookReleasesCompletionAfterRead(t, tc.recordedHead, tc.webhookDelivered, tc.repeatsEdge)
		})
	}
}

func testWebhookReleasesCompletionAfterRead(t *testing.T, recordedHead string, webhookDelivered, repeatsEdge bool) {
	t.Helper()
	const key = "LEGION-208"
	intermediate := "a0de0000000000000000000000000000000000dd"
	delayedFrom := headSHA
	if repeatsEdge {
		intermediate = headSHA
		delayedFrom = pushedSHA
	}
	github := newHandoffGitHub(t)
	before := github.pullUpdatedAt
	after := before.Add(time.Second)
	github.set(func(g *handoffGitHub) {
		g.pullHead, g.pullUpdatedAt = pushedSHA, after
	})
	engine := handoffEngine()
	var h *harness
	h = newWorkflowHandoffHarness(t, github, io.Discard, func(opts *Options) {
		opts.Dispatch = beforeHandoffWrite{Client: opts.Dispatch, before: func(ctx context.Context) error {
			_, _, pr := handoffRecord(t, h, key)
			if recordedHead == "" {
				if pr != nil {
					t.Fatalf("the completion invented a pull request before its opened webhook: %+v", pr)
				}
				_, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "intermediate-opened", intake.PullRequestOpened{
					Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Base: "main", HeadSHA: intermediate, UpdatedAt: after,
				}, engine)
				return err
			}
			if pr == nil || pr.HeadSHA != pushedSHA || !pr.HeadUpdatedAt.Equal(after) {
				t.Fatalf("before the report, want the confirmed head recorded at the time GitHub showed, got %+v", pr)
			}
			// The webhook for the preceding head arrives in the same GitHub second.
			_, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "intermediate-head", intake.PullRequestSynchronized{
				Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Before: delayedFrom, HeadSHA: intermediate, UpdatedAt: after,
			}, engine)
			return err
		}}
	})
	seedIssueAt(t, h, key, phase.Implementing)
	if recordedHead != "" {
		recordedAt := before
		if recordedHead == pushedSHA {
			recordedAt = after
		}
		seedPullRequestAt(t, h, key, recordedHead, recordedAt)
	}
	confirmed := intake.PullRequestSynchronized{
		Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Before: intermediate, HeadSHA: pushedSHA, UpdatedAt: after,
	}
	if webhookDelivered {
		applyEntryFact(t, h, engine, "confirmed-head-webhook", confirmed)
	}
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "fixed",
		Commit: pushedSHA, Report: implementer.report("implement", 1)}))
	if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row == nil || row.HandoffCommit != pushedSHA ||
		pr == nil || pr.HeadSHA != intermediate {
		t.Fatalf("want the accepted completion held for its own head, got phase %s, report %+v, pull request %+v", at, row, pr)
	}
	var wantPaths []string
	if recordedHead != "" {
		wantPaths = []string{"pulls/42"}
	}
	if served := github.serves(); !slices.Equal(served, wantPaths) {
		t.Errorf("GitHub served %v, want %v", served, wantPaths)
	}
	if webhookDelivered {
		result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", "confirmed-head-webhook", confirmed, engine)
		if err != nil || !result.Duplicate {
			t.Fatalf("redelivering the original webhook = %+v, %v; want duplicate", result, err)
		}
		if at, _, pr := handoffRecord(t, h, key); at != phase.Implementing || pr == nil || pr.HeadSHA != intermediate {
			t.Fatalf("redelivery moved the held completion or the pull request: phase %s, pull request %+v", at, pr)
		}
	}

	final := intake.PullRequestSynchronized{
		Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Before: intermediate, HeadSHA: pushedSHA, UpdatedAt: after,
	}
	if webhookDelivered && !repeatsEdge {
		// The daemon's per-issue read confirms GitHub's head after the delayed webhook moved it.
		final.Before, final.ReadHeadSHA, final.ReadHeadUpdatedAt = "", intermediate, after
	}
	applyEntryFact(t, h, engine, "corrected-head-observation", final)
	if at, _, pr := handoffRecord(t, h, key); pr == nil || pr.HeadSHA != pushedSHA || at != phase.Testing {
		t.Fatalf("the webhook should release the held completion at %s, got phase %s and pull request %+v", pushedSHA, at, pr)
	}
	if run := entryRunOf(t, h, key, claim.RoleTester); run.StartCommit != pushedSHA {
		t.Errorf("tester start commit after the webhook = %q, want %q", run.StartCommit, pushedSHA)
	}
}

// One call finishes a step: the implementer's completion carries its report and names no record,
// and the daemon writes the record itself under the claim's session, keyed by the completion, then
// applies the completion naming that record. The step moves on, and the tester's task carries the
// report verbatim with its phase word, the record's version, its author and its head. The same
// completion sent again once it moved the issue on - after a lost answer - is of the same phase,
// so it takes the same key: it is answered HANDOFF_ALREADY_RECORDED, and its record written again
// under that key is the first, which Dispatch replays, so no second record is written. Sent again
// with another report it is HANDOFF_RETRY_CHANGED. Neither moves anything.
func TestOneCallFinishesAStepWithTheReportTheDaemonWrites(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	report := `{"head":"` + headSHA + `","note":"the empty list is covered"}`
	complete := func(report string) *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": implementer.grant(t), "summary": "implemented", "verdict": "", "commit": headSHA, "report": report,
		}, nil)
	}

	completion(t, complete(report))
	assertIssuePhase(t, h, phase.Testing)
	if len(h.handoffs.written) != 1 {
		t.Fatalf("the daemon wrote %d handoff records, want the one the completion's report is: %+v", len(h.handoffs.written), h.handoffs.written)
	}
	written := h.handoffs.written[0]
	if written.issue != "LEGION-208" || written.phase != "implement" || written.session != implementer.session || written.body != report {
		t.Fatalf("the daemon wrote %+v, want LEGION-208's implement record of the report under the claim's session %s", written, implementer.session)
	}
	if !regexp.MustCompile(`^legion-handoff-[0-9a-f]{64}$`).MatchString(written.key) {
		t.Fatalf("the record was written under the key %q, want legion-handoff- and the hex SHA-256 of the completion's key", written.key)
	}
	if row := phaseRowOf(t, h, "LEGION-208", claim.RoleImplementer); row == nil || row.HandoffRecord != written.record.ID || row.HandoffVersion != written.record.Version || row.HandoffCommit != headSHA {
		t.Fatalf("the implementer's row is %+v, want the record the daemon wrote, %+v, at %s", row, written.record, headSHA)
	}
	_, start := queuedStart(t, h, "LEGION-208", claim.RoleTester)
	for _, want := range []string{report, fmt.Sprintf("implement version %d", written.record.Version), "implementer", implementer.session, "Handoff commit: " + headSHA} {
		if !strings.Contains(start.Task, want) {
			t.Fatalf("the tester's task is %q, want it to carry %q", start.Task, want)
		}
	}

	if message := refused(t, complete(report), http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); !strings.Contains(message, "the implementer completion of phase implementing ") {
		t.Fatalf("the refusal of the completion sent again = %q, want it to name implementing, the phase the completion is of, not testing, where the issue stands now", message)
	}
	refused(t, complete(`{"head":"`+headSHA+`","note":"reworded"}`), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	if len(h.handoffs.written) != 1 {
		t.Fatalf("the completion sent again wrote %d records, want the first alone", len(h.handoffs.written))
	}
	assertIssuePhase(t, h, phase.Testing)
}

// A plugin from contract 46 to 85 sends `ready` on every handoff_complete, `false` on a phase
// completion and on a check report. The daemon reads `false` by name and ignores it, so such a
// completion is applied as any completion is, rather than refused for a member the request type
// does not name.
func TestHandoffCompleteAsAPluginAt85SendsItWithReadyFalseIsApplied(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 2)

	// The body the plugin at 85 builds (pi-shared's legion-phase-ops.ts, completeHandoff): every
	// member its strict request schema names, `verdict` empty for an implementer and `ready`
	// false.
	completion(t, h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": implementer.grant(t), "summary": "implemented", "verdict": "", "ready": false,
		"commit": headSHA, "report": written,
	}, nil))
	if fact := lastCompletion(t, facts); fact.Commit != headSHA || fact.HandoffRecord != h.writtenRecord(written).ID || fact.Role != claim.RoleImplementer || fact.Summary != "implemented" {
		t.Fatalf("completion = %+v, want the implementer's naming the record of %s at the commit it reported, %s", fact, written, headSHA)
	}
}

// A merger's READY from a plugin below contract 86 sends `ready: true`, which at 85 armed the
// daemon's merge. No daemon at 86 or later merges, so accepting it would record a completion that
// merges nothing: the call is refused with a code of its own, and nothing is recorded.
func TestHandoffCompleteWithReadyTrueIsRefused(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)

	message := refused(t, h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(t), "summary": "READY", "verdict": "", "ready": true, "commit": headSHA,
	}, nil), http.StatusBadRequest, "READY_RETIRED")
	if message != readyRetired {
		t.Fatalf("the refusal is %q, want %q", message, readyRetired)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refused READY = %#v, want none", got)
	}
}

// `ready` is read by name as a boolean, which is what every plugin from 46 to 85 sends. A `ready`
// of another type is no body any plugin builds, and the decoder's type check refuses it before
// the route reads anything: the refusal names the field's type, and nothing is recorded.
func TestHandoffCompleteWithReadyNotABooleanIsRefused(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Merging)
	merger := newLiveClaim(t, h, "LEGION-208", claim.RoleMerger)

	message := refused(t, h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": merger.grant(t), "summary": "READY", "verdict": "", "ready": "true", "commit": headSHA,
	}, nil), http.StatusBadRequest, "")
	for _, want := range []string{"invalid request body", "HandoffCompleteRequest.ready", "of type bool"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", message, want)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the refused ready of a string = %#v, want none", got)
	}
}

// With no recorded number the route takes the report without contacting GitHub. Only an opened
// event for the task at its report's commit can start the next step.
func TestHandoffCompleteWaitsForAnOpenedEventWhenTheNumberIsUnknown(t *testing.T) {
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)
	complete := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})
	}

	response := complete()
	if served := github.serves(); len(served) != 0 {
		t.Errorf("GitHub served %v before an opened event, want no requests", served)
	}
	completion(t, response)
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr != nil {
		t.Fatalf("after the report LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with the report at %s and no pull request", at, row, pr, headSHA)
	}

	applyEntryFact(t, h, handoffEngine(), "opened-42", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt,
	})
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.Number != 42 {
		t.Fatalf("after the opened event LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42", at, row, pr, headSHA)
	}
	if run := entryRunOf(t, h, "LEGION-208", claim.RoleTester); run.StartCommit != headSHA {
		t.Errorf("tester start commit after the opened event = %q, want %q", run.StartCommit, headSHA)
	}
	if served := github.serves(); len(served) != 0 {
		t.Errorf("GitHub served %v, want no requests to release a completion from the opened event", served)
	}
}

func TestAReportWaitingForItsPullRequestTellsOnlyItsImplementerOnce(t *testing.T) {
	const key = "LEGION-208"
	for _, numbered := range []bool{false, true} {
		t.Run(map[bool]string{false: "unnumbered", true: "numbered"}[numbered], func(t *testing.T) {
			github := newHandoffGitHub(t)
			h := newWorkflowHandoffHarness(t, github, io.Discard)
			seedIssueAt(t, h, key, phase.Implementing)
			commit := headSHA
			if numbered {
				recordPullRequest(t, h, record.PullRequestOpen)
				github.set(func(g *handoffGitHub) { g.fail["pulls/42"] = http.StatusBadGateway })
				commit = pushedSHA
			}
			implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
			req := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
				Commit: commit, Report: implementer.report("implement", 1)}
			completion(t, h.complete(req))
			if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row == nil ||
				row.HandoffCommit != commit || (pr != nil) != numbered {
				t.Fatalf("completion left %s, report %+v and PR %+v; want the accepted report to wait", at, row, pr)
			}
			if !numbered {
				refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
				if served := github.serves(); len(served) != 0 {
					t.Fatalf("the unnumbered completion and retry read GitHub: %v", served)
				}
			}
			var count int
			var to, body, waitForClaim string
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'role'), ''),
				coalesce(max(payload->>'body'), ''), coalesce(max(payload->>'waitForClaim'), '')
				from outbox where issue = $1 and kind = $2`,
				key, record.OutboxKindRoleMessage).Scan(&count, &to, &body, &waitForClaim); err != nil {
				t.Fatal(err)
			}
			if numbered {
				if count != 0 {
					t.Fatalf("the numbered held report queued %d role messages, want none", count)
				}
				return
			}
			const want = "Your report waits until the daemon records its pull request. If you have not opened it, open it now."
			if count != 1 || to != string(implementer.token) || body != want || waitForClaim != "true" {
				t.Fatalf("queued %d role messages, last to %q: %q (waitForClaim %q); want one kept message to %q: %q", count, to, body, waitForClaim, implementer.token, want)
			}
		})
	}
}

// When GitHub fails to read a known pull request, the completion is judged on the recorded
// head. A report at that head still moves the issue to testing.
func TestHandoffCompleteAppliesTheCompletionWhenGitHubFailsTheRead(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls/42"] = http.StatusBadGateway })
	var logs bytes.Buffer
	h := newWorkflowHandoffHarness(t, github, &logs)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.HeadSHA != headSHA {
		t.Fatalf("after the failed read LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at the recorded head %s", at, row, pr, headSHA)
	}
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42"}) {
		t.Errorf("GitHub served %v, want only the failed numbered read", served)
	}
	warnings := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "pullRequest=42") && strings.Contains(line, "status=502") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("logged %d warnings naming the failed read, want 1; log:\n%s", warnings, logs.String())
	}
}

// A completion without a recorded pull request is held in implementing. An opened event moves
// the issue on only at the commit the report names. A pull request that opens at another head moves
// nothing. The implementer's completion at the held commit sent again is the same completion (its
// key names the commit and the entry), answered HANDOFF_ALREADY_RECORDED with nothing changed; its
// completion at the pull request's head moves the issue to its task's next step (testing, in the
// default steps this issue walks). A pull request that opens at the held commit moves the issue,
// as before. The refusal of a first completion at another head than the open pull request's,
// HANDOFF_NO_PULL_REQUEST, is handoff_base_test.go's.
func TestAHeldCompletionWaitsForAPullRequestAtItsOwnHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opened string
		want   phase.Phase
	}{
		{"a pull request opened at another head", pushedSHA, phase.Implementing},
		{"a pull request opened at the held commit", headSHA, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := newHandoffGitHub(t)
			h := newWorkflowHandoffHarness(t, github, io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			complete := func(commit string, version int) *httptest.ResponseRecorder {
				t.Helper()
				return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: commit,
					Report: implementer.report("implement", version)})
			}

			completion(t, complete(headSHA, 1))
			if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr != nil {
				t.Fatalf("after the completion without a known pull request, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with the completion at %s held and no pull request",
					at, row, pr, headSHA)
			}

			// The pull request opens, as its webhook tells the workflow, whose engine raises the held
			// completion's pull_request event to the workflow core (handoffEngine).
			applyEntryFact(t, h, handoffEngine(), "opened", intake.PullRequestOpened{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Base: "main",
				HeadSHA: tc.opened, UpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
			at, row, pr := handoffRecord(t, h, "LEGION-208")
			if at != tc.want || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != tc.opened {
				t.Fatalf("after #42 opened at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want %s with the completion at %s and #42 open at %s",
					tc.opened, at, row, pr, tc.want, headSHA, tc.opened)
			}
			if tc.want != phase.Implementing {
				return
			}

			github.set(func(g *handoffGitHub) { g.pullHead = pushedSHA })
			refused(t, complete(headSHA, 1), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			if at, row, _ := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || row.HandoffVersion != 1 {
				t.Fatalf("after the repeat LEGION-208 is in %s with implementer row %+v, want implementing with version 1 at %s still the completion held", at, row, headSHA)
			}

			completion(t, complete(pushedSHA, 2))
			if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != pushedSHA || row.HandoffVersion != 2 || pr == nil || pr.HeadSHA != pushedSHA {
				t.Fatalf("after the completion at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s, the second record the daemon wrote (version 2), on #42 at %s",
					pushedSHA, at, row, pr, pushedSHA, pushedSHA)
			}
		})
	}
}

// A completion applied with GitHub's read failing has only the record to say where its pull
// request stands. With the record holding the pull request open at another head than the
// completion's commit, the completion is held in implementing, as with none recorded, and the
// synchronize that brings the head to its commit moves the issue to its task's next step
// (testing, in the default steps this issue walks).
func TestAnUnreadCompletionWaitsForTheRecordedPullRequestToReachItsCommit(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls/42"] = http.StatusBadGateway })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", pushedSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.HeadSHA != pushedSHA {
		t.Fatalf("after the completion at %s GitHub failed the read for, LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with the completion held and #42 still at %s",
			headSHA, at, row, pr, pushedSHA)
	}

	// The push of the completion's commit reaches the record, as its synchronize tells the workflow,
	// whose engine raises the held completion's pull_request event to the workflow core.
	applyEntryFact(t, h, handoffEngine(), "synchronize", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208",
		Base: "main", Before: pushedSHA, HeadSHA: headSHA, UpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.HeadSHA != headSHA {
		t.Fatalf("after #42 moved to %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42 at %s",
			headSHA, at, row, pr, headSHA, headSHA)
	}
}

// If the implementer sends another report before the opened webhook arrives, it replaces the
// held report. An opened event at the newer head starts testing of that report, without a
// missing-pull-request notice for the old one.
func TestAnOpenedEventReleasesTheLatestHeldCompletion(t *testing.T) {
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	complete := func(commit string, version int) *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: commit,
			Report: implementer.report("implement", version)})
	}
	completion(t, complete(headSHA, 1))
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr != nil {
		t.Fatalf("after the first report LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with the completion at %s held and no pull request",
			at, row, pr, headSHA)
	}

	github.set(func(g *handoffGitHub) { g.pullHead = pushedSHA })
	completion(t, complete(pushedSHA, 2))
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != pushedSHA || row.HandoffVersion != 2 || pr != nil {
		t.Fatalf("after the replacement LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with version 2 held at %s", at, row, pr, pushedSHA)
	}
	if served := github.serves(); len(served) != 0 {
		t.Errorf("GitHub served %v before the opened event, want no requests", served)
	}

	applyEntryFact(t, h, handoffEngine(), "opened-42", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: pushedSHA, UpdatedAt: github.pullUpdatedAt,
	})
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Testing || row == nil || row.HandoffCommit != pushedSHA || pr == nil || pr.HeadSHA != pushedSHA {
		t.Fatalf("after the completion at %s, LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42 at %s",
			pushedSHA, at, row, pr, pushedSHA, pushedSHA)
	}
	var told int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'pull-request-missing'`).Scan(&told); err != nil {
		t.Fatalf("count the pull-request-missing notices: %v", err)
	}
	if told != 0 {
		t.Fatalf("the architect was told pull-request-missing %d times, want none: #42 opened at the replacement report's head", told)
	}
}

func TestACompletionsOwnSynchronizeTellsNothingOfTheCompletionItReplaces(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failWrite bool
	}{
		{name: "replacement succeeds"},
		{name: "Dispatch fails then the worker retries", failWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key, noticeKind = "LEGION-208", "pull-request-missing"
			const older = "0dd0000000000000000000000000000000000001"
			github := newHandoffGitHub(t)
			github.set(func(g *handoffGitHub) { g.fail["pulls/42"] = http.StatusBadGateway })
			h := newWorkflowHandoffHarness(t, github, io.Discard)
			seedIssueAt(t, h, key, phase.Implementing)
			seedPullRequestAt(t, h, key, older, github.pullUpdatedAt)
			implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
				Report: implementer.report("implement", 1)}))
			if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA ||
				pr == nil || pr.HeadSHA != older {
				t.Fatalf("want earlier completion held on the older pull request head, got %s, %+v, %+v", at, row, pr)
			}
			if got := noticesOfKindOn(t, h, key, noticeKind); got != 1 {
				t.Fatalf("original held report queued %d notices, want one", got)
			}

			github.set(func(g *handoffGitHub) {
				delete(g.fail, "pulls/42")
				g.pullHead = pushedSHA
				g.pullUpdatedAt = g.pullUpdatedAt.Add(time.Second)
			})
			request := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented again", Commit: pushedSHA,
				Report: implementer.report("implement", 2)}
			if tc.failWrite {
				h.handoffs.handoffErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "database unavailable"}
				refused(t, h.complete(request), http.StatusBadGateway, "DISPATCH_WRITE_FAILED")
				if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA ||
					pr == nil || pr.HeadSHA != pushedSHA {
					t.Fatalf("want only the new head recorded after the failed write, got %s, %+v, %+v", at, row, pr)
				}
				h.handoffs.handoffErr = nil
			}
			completion(t, h.complete(request))
			assertIssuePhase(t, h, phase.Testing)
			if run := entryRunOf(t, h, key, claim.RoleTester); run.StartCommit != pushedSHA {
				t.Errorf("tester start commit = %q, want %q", run.StartCommit, pushedSHA)
			}
			if got := noticesOfKindOn(t, h, key, noticeKind); got != 1 {
				t.Errorf("completion's own synchronize increased the missing-pull-request notices to %d, want one", got)
			}
		})
	}
}

// recordPullRequest records LEGION-208's pull request #42 on acme/widgets in state, at headSHA.
func recordPullRequest(t *testing.T, h *harness, state record.PullRequestState) {
	t.Helper()
	recorded := record.PullRequest{State: state, Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headSHA, Failing: []string{}}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(context.Background(), tx, recorded)
	}); err != nil {
		t.Fatalf("record the %s pull request: %v", state, err)
	}
}

// A recorded pull request closed without merging is no open one: with none open on GitHub the
// completion is refused naming it, since its close told the architect, which decides the issue's
// phase, and nothing is recorded.
func TestHandoffCompleteNamesTheClosedPullRequestTheRecordHolds(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.pullState = "closed" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	recordPullRequest(t, h, record.PullRequestClosed)
	_, _, before := handoffRecord(t, h, "LEGION-208")
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	want := "no open pull request on acme/widgets legion/LEGION-208; nothing was recorded. Open the pull request and complete again. pull request #42 is closed; your architect was told and decides this issue's phase."
	if message != want {
		t.Fatalf("refusal = %q, want %q", message, want)
	}
	at, row, pr := handoffRecord(t, h, "LEGION-208")
	if at != phase.Implementing || row != nil || !reflect.DeepEqual(pr, before) {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with no row and the record as it was, %+v", at, row, pr, before)
	}
}

func TestHandoffCompleteWaitsForTheReopenedEventOfTheRecordedPullRequest(t *testing.T) {
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	recordPullRequest(t, h, record.PullRequestClosed)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	written := implementer.report("implement", 1)
	complete := func() *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
			Commit: headSHA, Report: written})
	}
	message := refused(t, complete(), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	if !strings.Contains(message, "Wait for the opened or reopened event, then complete again.") {
		t.Fatalf("refusal = %q, want the implementer to wait for the reopened event", message)
	}
	if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row != nil ||
		pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("detail alone reopened #42 or applied the report: %s, %+v, %+v", at, row, pr)
	}
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42"}) {
		t.Errorf("GitHub served %v, want only the recorded number", served)
	}
	applyEntryFact(t, h, handoffEngine(), "reopened-42", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Base: "main",
		HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt, Reopened: true,
	})
	assertIssuePhase(t, h, phase.Implementing)
	completion(t, complete())
	assertIssuePhase(t, h, phase.Testing)
}

// The recorded merge lets the completion move the task even without reading GitHub.
func TestHandoffCompleteOnAMergedPullRequestMovesTheIssueToTesting(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.pullState, g.merged = "closed", true })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	recordPullRequest(t, h, record.PullRequestMerged)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))
	at, row, pr := handoffRecord(t, h, "LEGION-208")
	if at != phase.Testing || row == nil || row.HandoffCommit != headSHA || pr == nil || pr.State != record.PullRequestMerged || pr.Number != 42 {
		t.Fatalf("after the completion LEGION-208 is in %s with implementer row %+v and pull request %+v, want testing at %s on #42 still merged", at, row, pr, headSHA)
	}
	if served := github.serves(); len(served) != 0 {
		t.Errorf("GitHub served %v, want no read after a recorded merge", served)
	}
}

func TestHandoffCompleteNamesAMergeGitHubReportsBeforeTheEvent(t *testing.T) {
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.pullState, g.merged = "closed", true })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	recordPullRequest(t, h, record.PullRequestOpen)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
		Commit: headSHA, Report: implementer.report("implement", 1)}), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	if !strings.Contains(message, "GitHub shows pull request acme/widgets#42 merged.") ||
		!strings.Contains(message, "Wait for the merge event") || strings.Contains(message, "Open the pull request") {
		t.Fatalf("refusal = %q; want the recorded number and a wait for the merge event, not a new pull request", message)
	}
	if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row != nil || pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("numbered read alone changed %s to phase %s, report %+v, PR %+v", key, at, row, pr)
	}
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42"}) {
		t.Fatalf("GitHub served %v, want only the recorded number", served)
	}
}

// A completion's report is held to its rule before anything is read or recorded: a planner's
// completion of planning must carry one, of one JSON object within the cap, and a completion
// naming the record a worker wrote itself is refused HANDOFF_RECORD_RETIRED. The corrected
// completion - a planner's here, which names no commit - is then applied under the same key,
// naming the record the daemon wrote of its report under the claim's session.
func TestHandoffCompleteHoldsTheReportToItsRule(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		request    HandoffCompleteRequest
	}{
		{name: "no report", code: "HANDOFF_REPORT_REQUIRED"},
		{name: "a report that is no JSON object", code: "HANDOFF_REPORT_INVALID", request: HandoffCompleteRequest{Report: `["planned"]`}},
		{name: "a report that is no JSON", code: "HANDOFF_REPORT_INVALID", request: HandoffCompleteRequest{Report: `{"planned"`}},
		{name: "a report over the cap", code: "HANDOFF_REPORT_INVALID",
			request: HandoffCompleteRequest{Report: `{"note":"` + strings.Repeat("x", dispatch.DispatchHandoffBodyMax) + `"}`}},
		{name: "a record the worker wrote", code: "HANDOFF_RECORD_RETIRED",
			request: HandoffCompleteRequest{Report: `{"note":"planned"}`, HandoffID: new("00000000-0000-0000-0000-000000000001"), HandoffVersion: new(1)}},
		{name: "a record named by an empty id and version 0", code: "HANDOFF_RECORD_RETIRED",
			request: HandoffCompleteRequest{Report: `{"note":"planned"}`, HandoffID: new(""), HandoffVersion: new(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", phase.Planning)
			planner := newLiveClaim(t, h, "LEGION-208", claim.RolePlanner)
			request := tc.request
			request.GrantID, request.Summary = planner.grant(t), "planned"
			refused(t, h.complete(request), http.StatusBadRequest, tc.code)
			if got := recordedCompletions(t, h, claim.RolePlanner); got != 0 || len(h.handoffs.written) != 0 {
				t.Fatalf("the refused completion left %d planner completions recorded and wrote %+v, want neither", got, h.handoffs.written)
			}

			report := planner.report("plan", 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: planner.grant(t), Summary: "planned", Report: report}))
			written := h.writtenRecord(report)
			if fact := lastCompletion(t, facts); fact.Role != claim.RolePlanner || fact.HandoffRecord != written.ID || fact.HandoffVersion != written.Version ||
				fact.Report != report || fact.Session != planner.session || fact.Commit != "" {
				t.Fatalf("the corrected completion = %+v, want the planner's naming %+v with its report under %s and no commit", fact, written, planner.session)
			}
		})
	}
}

// A handoff record Dispatch did not take is DISPATCH_WRITE_FAILED, 502, with nothing applied, and
// the same completion sent again once Dispatch takes it is applied, naming the one record written.
func TestACompletionWhoseRecordDispatchDidNotTakeAppliesNothing(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	report := tester.report("test", 1)
	request := func() HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: report}
	}

	h.handoffs.handoffErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "database unavailable"}
	if message := refused(t, h.complete(request()), http.StatusBadGateway, "DISPATCH_WRITE_FAILED"); !strings.Contains(message, "database unavailable") {
		t.Fatalf("the refusal %q does not name Dispatch's answer", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the completion whose record Dispatch did not take applied %#v, want nothing", got)
	}

	h.handoffs.handoffErr = nil
	completion(t, h.complete(request()))
	if len(h.handoffs.written) != 1 {
		t.Fatalf("the daemon wrote %+v, want one record", h.handoffs.written)
	}
	if fact := lastCompletion(t, facts); fact.HandoffRecord != h.writtenRecord(report).ID || fact.Report != report {
		t.Fatalf("the completion sent again = %+v, want it naming the record of its report", fact)
	}
}

// A completion whose record Dispatch took and whose fact did not apply, sent again with another
// report, is the same completion changed: Dispatch refuses the key with another body (KEY_REUSED),
// so it is HANDOFF_RETRY_CHANGED, 409, and nothing is applied; the completion sent again with its
// first report is applied, naming the record Dispatch replays, and no second record is written.
// Once it is applied and the issue stands where it did, the same completion sent again is answered
// HANDOFF_ALREADY_RECORDED and writes no second record, and with another report it is
// HANDOFF_RETRY_CHANGED again: the applied completion's report is written again under its key.
func TestAChangedRetryOfACompletionIsRefusedBeforeAndAfterItApplies(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	first, changed := tester.report("test", 1), tester.report("test", 2)
	complete := func(report string) *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: report})
	}

	facts.err = errors.New("the fact's transaction fails")
	refused(t, complete(first), http.StatusInternalServerError, "FACT_APPLY_FAILED")
	facts.err = nil
	refused(t, complete(changed), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the changed completion applied %#v, want nothing", got)
	}
	completion(t, complete(first))
	if len(h.handoffs.written) != 1 {
		t.Fatalf("the daemon wrote %+v, want the first record alone", h.handoffs.written)
	}
	if fact := lastCompletion(t, facts); fact.HandoffRecord != h.writtenRecord(first).ID || fact.Report != first {
		t.Fatalf("the completion sent again = %+v, want it naming the record of its first report", fact)
	}
	refused(t, complete(first), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	refused(t, complete(changed), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	if got := facts.recorded(); len(got) != 1 || len(h.handoffs.written) != 1 {
		t.Fatalf("the retries of the applied completion applied %#v and wrote %+v, want the first of each alone", got, h.handoffs.written)
	}
}

// A completion that arrives after the issue has left its role's phase - the reviewer's, once its
// own request for changes moved the issue to implementing - is of the phase the role left, and the
// workflow core records it there for the next phase to read (its left-phase rule): the daemon writes
// the reviewer's report as the review record and the row names it.
func TestHandoffCompleteRecordsALateCompletionOfThePhaseItLeft(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedEntry(t, h, "LEGION-208", claim.RoleReviewer, 1)
	// The reviewer's run of reviewing, step 4 of the default plan, which its request for changes
	// ended when it moved the task back to its implementer's step: the run the late completion is
	// of (record.Run.Phase).
	ranStep(t, h, "LEGION-208", plan.DefaultTask, 4, freshSessionToken(t, "LEGION-208", claim.RoleReviewer), false)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	report := reviewer.report("review", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Report: report}))
	written := h.writtenRecord(report)
	if row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer); row == nil || row.HandoffRecord != written.ID || row.HandoffReport != report ||
		row.HandoffSession != reviewer.session || written.Phase != "review" {
		t.Fatalf("the reviewer's row after its late completion = %+v, want it naming the review record %+v of its report", row, written)
	}
	assertIssuePhase(t, h, phase.Implementing)
}

// The reviewer's own approval moves the issue on as well: the review event takes reviewing to the
// task's next step, accepting in the default steps this issue walks, the architect's sign-off and
// a phase that ends with no handoff record, before the reviewer's completion lands. That
// completion is still of reviewing, the phase the reviewer left, so the route reads its own new
// review record back against reviewing's word rather than refusing a record for accepting, and
// the engine records it on the reviewer's row and leaves the issue in accepting for the architect.
func TestHandoffCompleteRecordsALateCompletionOfReviewingWhileTheIssueIsAccepting(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Accepting)
	seedApproval(t, h, "LEGION-208", "ccddee")
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	markPhaseStarted(t, h, "LEGION-208", claim.RoleReviewer)
	own := reviewer.report("review", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "approved", Report: own}))
	if row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer); row == nil || row.HandoffRecord != h.writtenRecord(own).ID || row.HandoffVersion != 1 {
		t.Fatalf("the reviewer's row after its late completion = %+v, want it naming the record of %s, version 1", row, own)
	}
	assertIssuePhase(t, h, phase.Accepting)
}

// markPhaseStarted adds the durable start without replacing a fixture's review decision: role's
// entry 1 on the run of its step (seedEntryRun), which leaves its phases row as it stands.
func markPhaseStarted(t *testing.T, h *harness, issue string, role claim.Role) {
	t.Helper()
	seedEntryRun(t, h, issue, role, record.RunEntry{Entry: 1, Task: "review this change"})
}

// A completion of a phase its role has left that names no record — its commit alone, as the
// `legion` tool sent one before it read the record of the phase the role left — is not asked for
// a record. A tester whose completion of testing was taken, and moved the issue to reviewing,
// sends the same completion again: its key names testing, the phase it is of, so it is answered
// HANDOFF_ALREADY_RECORDED. A tester of an issue held from testing is answered
// HANDOFF_NOT_CURRENT_PHASE. The tester's row and the issue's phase stay as they stood.
func TestHandoffCompleteAnswersALeftCompletionNamingNoRecordAsNoLongerTheRolesPhase(t *testing.T) {
	for _, tc := range []struct {
		name string
		// stand moves LEGION-208 from testing, its tester working, to where the late completion
		// finds it, and answers that phase.
		stand func(t *testing.T, h *harness, tester liveClaim) phase.Phase
		code  string
	}{
		{
			name: "its completion of testing taken, the issue in reviewing",
			stand: func(t *testing.T, h *harness, tester liveClaim) phase.Phase {
				completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
					Commit: headSHA, Report: tester.report("test", 1)}))
				return phase.Reviewing
			},
			code: "HANDOFF_ALREADY_RECORDED",
		},
		{
			name: "the issue held from testing",
			stand: func(t *testing.T, h *harness, _ liveClaim) phase.Phase {
				holdFrom(t, h, "LEGION-208", phase.Testing)
				return phase.Held
			},
			code: "HANDOFF_NOT_CURRENT_PHASE",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			at := tc.stand(t, h, tester)
			assertIssuePhase(t, h, at)
			before := phaseRowOf(t, h, "LEGION-208", claim.RoleTester)

			refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Commit: headSHA}),
				http.StatusConflict, tc.code)
			if after := phaseRowOf(t, h, "LEGION-208", claim.RoleTester); !reflect.DeepEqual(after, before) {
				t.Fatalf("the tester's row after the refusal = %+v, want it as it stood, %+v", after, before)
			}
			assertIssuePhase(t, h, at)
		})
	}
}

// An implementer whose issue has left implementing completes it in the shape the `legion` tool
// sends for an implement report that names no head, or for none at all: the commit its shared
// workspace stands on, a sibling role's, and no report (pi-shared's handoff-record.ts, its module
// doc's left-phase rule). The workflow core decides it as every completion of a left phase that
// carries no report (its left-phase rule): an implementer that left implementing before it completed -
// it moved the issue back to planning - would have its completion recorded, so one carrying no
// report is answered HANDOFF_REPORT_REQUIRED, and one whose completion of implementing was taken
// is answered HANDOFF_NOT_CURRENT_PHASE. The implementer's row stays as it stood either way, so
// the sibling's commit is never recorded as the implementer's handoff commit.
func TestHandoffCompleteRefusesAnImplementersLeftCompletionCarryingNoReport(t *testing.T) {
	sibling := strings.Repeat("c0de", 10)
	for _, tc := range []struct {
		name string
		// stand moves LEGION-208 from implementing, its implementer working, to where the late
		// completion finds it, and answers that phase.
		stand  func(t *testing.T, h *harness, implementer liveClaim) phase.Phase
		status int
		code   string
	}{
		{
			name: "it left implementing before it completed, moving the issue back to planning",
			stand: func(t *testing.T, h *harness, implementer liveClaim) phase.Phase {
				if moved := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{
					GrantID: implementer.grant(t), To: phase.Planning, Reason: "the plan misses a case",
				}, nil); moved.Code != http.StatusOK {
					t.Fatalf("the implementer's backward move to planning = %d: %s", moved.Code, moved.Body)
				}
				return phase.Planning
			},
			status: http.StatusBadRequest, code: "HANDOFF_REPORT_REQUIRED",
		},
		{
			name: "its completion of implementing taken, the issue in testing",
			stand: func(t *testing.T, h *harness, implementer liveClaim) phase.Phase {
				completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
					Commit: headSHA, Report: implementer.report("implement", 1)}))
				return phase.Testing
			},
			status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, "LEGION-208", phase.Implementing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			seedEntry(t, h, "LEGION-208", claim.RoleImplementer, 1)
			implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
			at := tc.stand(t, h, implementer)
			assertIssuePhase(t, h, at)
			before := phaseRowOf(t, h, "LEGION-208", claim.RoleImplementer)

			// The row is read before the answer, so a completion that was recorded shows what it
			// recorded.
			recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: sibling})
			if after := phaseRowOf(t, h, "LEGION-208", claim.RoleImplementer); !reflect.DeepEqual(after, before) {
				t.Fatalf("the implementer's row after its completion at %s (answered %d) = %+v, want it as it stood, %+v", sibling, recorder.Code, after, before)
			}
			refused(t, recorder, tc.status, tc.code)
			assertIssuePhase(t, h, at)
		})
	}
}

func TestHandoffCompleteEnforcesRoleSpecificFieldsAndDeduplicatesTheRecord(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)

	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	written := tester.report("test", 1)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "ran the suite", Report: written}), http.StatusBadRequest, "TESTER_VERDICT_REQUIRED")

	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Verdict: "pass", Commit: "bbccdd"}), http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")

	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
	completion(t, h.complete(request))
	// A retried completion of the same phase with the same report changes nothing, says so, and
	// writes no second record.
	request.GrantID = tester.grant(t)
	if message := refused(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); !strings.Contains(message, "with its test report") {
		t.Fatalf("refusal = %q, want it to name the report", message)
	}
	got := facts.recorded()
	if len(got) != 1 || len(h.handoffs.written) != 1 {
		t.Fatalf("handoff facts = %#v and records %+v, want one deduplicated fact of one record", got, h.handoffs.written)
	}
	fact, ok := got[0].(intake.HandoffComplete)
	if !ok || fact.Role != claim.RoleTester || fact.Verdict != "pass" || fact.HandoffRecord != h.writtenRecord(written).ID || fact.Commit != "" {
		t.Fatalf("handoff fact = %#v", got[0])
	}
}

// The implementer's retro writes no handoff, so it reports the commit the workspace stands on, the
// one its implementing round already reported: the completion is retro's own, not a repeat. Retro
// ends with no handoff record, and the workflow core refuses a completion carrying a report. Each
// completion rates the plan, as a production retro's does (handoff_rating_test.go).
func TestHandoffCompleteRecordsRetroAtTheCommitItStandsOn(t *testing.T) {
	github, facts := newHandoffGitHub(t), &factRecorder{}
	h := newWorkflowHandoffHarness(t, github, io.Discard, func(o *Options) { o.Handlers = append(o.Handlers, facts) })
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	seedIssueAt(t, h, "LEGION-208", phase.Retro)
	named := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee", Report: implementer.report("implement", 3),
		PlanRating: new(4), PlanReason: new("The plan fit the work.")}),
		http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED")
	if !strings.Contains(named, "completion of phase retro of LEGION-208 carries a report") {
		t.Fatalf("retro carrying a report was refused with %q; want the phase named", named)
	}
	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "retro done", Commit: "c0ffee",
		PlanRating: new(4), PlanReason: new("The plan fit the work.")})
	if recorder.Code != http.StatusOK {
		t.Fatalf("retro handoff = %d: %s", recorder.Code, recorder.Body)
	}
	if fact := lastCompletion(t, facts); fact.Summary != "retro done" || fact.Commit != "c0ffee" || fact.HandoffRecord != "" {
		t.Fatalf("handoff fact = %#v, want summary %q at c0ffee naming no record", fact, "retro done")
	}
	if served := github.serves(); len(served) != 0 {
		t.Fatalf("GitHub was asked for %v, want nothing for a phase whose completion reads no pull request", served)
	}
}

// checkOpenedAt is when seedCheck's production check opened: its identity
// (record.ProductionCheck.ID), which the look's own task carries and the route holds a report to.
var checkOpenedAt = time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)

// checkLookID is the look id seedCheck's check holds for its current look, look 2, the id the
// look's own task gives and its report gives back (record.ProductionCheck.CurrentLookID): 26
// base32 characters, as workflow's startLook makes one with crypto/rand's Text.
const checkLookID = "SEEDEDLOOKIDOFLOOKTWOABCDE"

// seedCheck records key's production check on acme/widgets#42 at look 2 — open, with its look
// open, unless closed — as the close and a pending first look leave it, with checkLookID as the
// id of look 2. role is the role the check records as its own (record.ProductionCheck.Role), the
// one whose reports it takes, and last marks the check's last look, after which no look follows.
func seedCheck(t *testing.T, h *harness, key string, role claim.Role, closed, last bool) {
	t.Helper()
	opened := checkOpenedAt
	woke := opened.Add(time.Hour)
	check := record.ProductionCheck{
		Issue: key, Project: testProject, Tree: key, Repo: "acme/widgets", Number: 42, MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0",
		OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Role: role, Looks: 2, LookOpen: true, LookWakeAt: &woke,
		LastWakeKind: "check wake", LastWakeDetail: "the deploy of the merge commit", LastWakeAt: &woke, Last: last,
		LookID: checkLookID, LookIDLook: 2, LookIDOpenedAt: opened,
	}
	if closed {
		check.LookOpen, check.ClosedAt, check.Outcome = false, &woke, record.CheckRecorded
	}
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(context.Background(), tx, check)
	})
	if err != nil {
		t.Fatalf("seed the production check of %s: %v", key, err)
	}
}

// checkWakeAt is the time a pending report of these tests names for its next look; the route
// reads that a pending names one, and the engine, which clamps it, is not in this harness.
var checkWakeAt = time.Date(2026, 10, 19, 9, 0, 0, 0, time.UTC)

// sameCheckReport says whether got is want, comparing the reports' wake times and check instants
// as instants: the report travels as JSON, so the fact the route applies carries a pointer of its
// own, and the check's OpenedAt is the one the store read back.
func sameCheckReport(got, want intake.CheckReport) bool {
	if (got.WakeAt == nil) != (want.WakeAt == nil) || (got.WakeAt != nil && !got.WakeAt.Equal(*want.WakeAt)) {
		return false
	}
	if !got.OpenedAt.Equal(want.OpenedAt) {
		return false
	}
	got.WakeAt, want.WakeAt = nil, nil
	got.OpenedAt, want.OpenedAt = time.Time{}, time.Time{}
	return got == want
}

// lastCheckReport is the newest check report facts recorded.
func lastCheckReport(t *testing.T, facts *factRecorder) intake.CheckReport {
	t.Helper()
	recorded := facts.recorded()
	if len(recorded) == 0 {
		t.Fatal("no fact reached the intake")
	}
	fact, ok := recorded[len(recorded)-1].(intake.CheckReport)
	if !ok {
		t.Fatalf("the fact recorded is %T, want a check report", recorded[len(recorded)-1])
	}
	return fact
}

// checkOpenedAt selects the check path. The role and the look id then identify which look the
// report records: the look the id names, the check's current one. The look pushed nothing, so it
// carries no commit, and it names one of the three verdicts. No phase run or GitHub read chooses
// the report kind. A repeated report of the same look and verdict is answered as already
// received. The fail, which closes the check on a result its agent recorded, carries the position
// the issue's Dispatch event log had reached (intake.CheckReport.ResultFloor); the pending and the
// pass carry none.
func TestHandoffCompleteRecordsACheckReportOfTheOpenLookWithoutACommit(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)
	token := implementer.token
	h.handoffs.issues = map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "done", LastSeq: 29}}

	for _, verdict := range []string{"pending", "fail", "pass"} {
		report := HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked: " + verdict, Verdict: verdict, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}
		want := intake.CheckReport{Issue: "LEGION-208", Claim: token, Look: 2, OpenedAt: checkOpenedAt, Verdict: verdict, Summary: "looked: " + verdict}
		if verdict == "pending" {
			report.WakeAt, want.WakeAt = &checkWakeAt, &checkWakeAt
		}
		if verdict == "fail" {
			want.ResultFloor = 29
		}
		completion(t, h.complete(report))
		if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
			t.Fatalf("check report = %+v, want %+v", got, want)
		}
	}
	if got := facts.recorded(); len(got) != 3 {
		t.Fatalf("facts = %#v, want the three reports", got)
	}
	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked again", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); !strings.Contains(message, "look 2") {
		t.Fatalf("refusal = %q, want it to name the look", message)
	}
	if got := facts.recorded(); len(got) != 3 {
		t.Fatalf("facts = %#v, want the repeated report deduplicated", got)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if len(github.bearers) != 0 {
		t.Fatalf("GitHub was called %d times for a check report, want never", len(github.bearers))
	}
}

// A check report names its verdict: one of pass, pending or fail, and nothing else, with nothing
// recorded otherwise.
func TestHandoffCompleteRefusesACheckReportWithoutOneOfTheThreeVerdicts(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

	for _, verdict := range []string{"", "maybe"} {
		if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: verdict, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusBadRequest, "CHECK_VERDICT_REQUIRED"); message != "a production check report names a verdict of pass, pending or fail" {
			t.Fatalf("refusal of verdict %q = %q, want the three named", verdict, message)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

// A call naming checkOpenedAt reports no check when none is open, whether none ever opened or
// an earlier look closed it. The route refuses it before any fact and never falls back to the
// phase path.
func TestHandoffCompleteRefusesALooksCallWhereNoCheckIsOpen(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	implementer.worksLook(t, 2, checkOpenedAt)

	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "CHECK_NOT_OPEN"); !strings.Contains(message, "no open production check opened at") {
		t.Fatalf("refusal with no check = %q", message)
	}
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, true, false)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}), http.StatusConflict, "CHECK_NOT_OPEN")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

// A second production check of the same issue — a rerun's, after the first closed (a child set
// back to todo, a root reopened inside its linger) and its merge opened another — counts its looks
// from one again, so its implementer's report on look 1 is a new fact, not the first check's
// report of the same look and verdict: the event a report is recorded under must tell the two
// checks apart (workflow.openCheck replaces the record; nothing clears processed_events). The
// first check's first look was reported pending, as a first look is; the rerun's must be too.
func TestHandoffCompleteTakesAReportOnALaterChecksLookAsANewFact(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	put := func(check record.ProductionCheck) {
		t.Helper()
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(context.Background(), tx, check)
		}); err != nil {
			t.Fatalf("put the production check: %v", err)
		}
	}
	opened := time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)
	first := record.ProductionCheck{
		Issue: "LEGION-208", Project: testProject, Tree: "LEGION-208", Repo: "acme/widgets", Number: 42, MergeSHA: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0",
		OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Role: claim.RoleImplementer, Looks: 1, LookOpen: true, LookWakeAt: &opened,
		LastWakeKind: "merge", LastWakeDetail: "a1b2c3d4e5f6a7b8c9d0a1b2c3d4e5f6a7b8c9d0", LastWakeAt: &opened,
		LookID: "FIRSTCHECKLOOKONEABCDEFGHI", LookIDLook: 1, LookIDOpenedAt: opened,
	}
	put(first)
	implementer.worksLook(t, 1, opened)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no production carries the merge yet", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &opened, LookID: first.LookID}))
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("facts after the first check's report = %#v, want one", got)
	}

	// The first check closed as not run when the child was set back to todo; the rerun merged a
	// day later, and the merge opened the issue's second check at its first look.
	closed := opened.Add(2 * time.Hour)
	first.LookOpen, first.ClosedAt, first.Outcome = false, &closed, record.CheckNotRun
	put(first)
	reopened := opened.Add(24 * time.Hour)
	second := first
	second.MergeSHA, second.OpenedAt, second.BoundAt = "f00dfeedf00dfeedf00dfeedf00dfeedf00dfeed", reopened, reopened.Add(336*time.Hour)
	second.Looks, second.LookOpen, second.LookWakeAt = 1, true, &reopened
	second.LastWakeDetail, second.LastWakeAt = second.MergeSHA, &reopened
	second.ClosedAt, second.Outcome = nil, ""
	second.LookID, second.LookIDOpenedAt = "SECONDCHECKLOOKONEABCDEFGH", reopened
	put(second)
	implementer.worksLook(t, 1, reopened)

	answer := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no production carries the rerun's merge yet", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &reopened, LookID: second.LookID})
	if answer.Code != http.StatusOK {
		t.Fatalf("the rerun's first look reported pending = %d: %s; want it taken as the second check's own report, not the first check's", answer.Code, answer.Body)
	}
	want := intake.CheckReport{Issue: "LEGION-208", Claim: implementer.token, Look: 1, OpenedAt: reopened, Verdict: "pending", Summary: "no production carries the rerun's merge yet", WakeAt: &checkWakeAt}
	if got := facts.recorded(); len(got) != 2 || !sameCheckReport(lastCheckReport(t, facts), want) {
		t.Fatalf("facts after the second check's report = %#v, want the first check's report and then %+v", got, want)
	}
}

// recordedCheck is key's production check as the record holds it now.
func recordedCheck(t *testing.T, h *harness, key string) record.ProductionCheck {
	t.Helper()
	var check *record.ProductionCheck
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = record.NewStore().NewestProductionCheck(ctx, tx, key)
		return err
	}); err != nil || check == nil {
		t.Fatalf("read the production check of %s = %v, %v", key, check, err)
	}
	return *check
}

// checkEvents is how many check reports of key the intake has marked processed.
func checkEvents(t *testing.T, h *harness, key string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "check:"+key+":%").Scan(&count); err != nil {
		t.Fatalf("count the check reports of %s the intake processed: %v", key, err)
	}
	return count
}

// A pending report names when the check is next looked at: the checking agent names its own next
// look, and nothing else would start one. Without it the report is refused CHECK_WAKE_REQUIRED
// before the fact is applied, so no event is marked processed, the look stays open, and the same
// report sent again with a time is recorded under the event the refused one would have taken.
func TestACheckReportOfAPendingWithoutAWakeIsRefusedAndTheSameReportWithOneIsRecorded(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, false)
	implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no deploy carries the merge", Verdict: "pending", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
		http.StatusBadRequest, "CHECK_WAKE_REQUIRED")
	if !strings.Contains(message, "wakeAt") || !strings.Contains(message, "look 2 stays open") {
		t.Fatalf("refusal = %q, want it to name wakeAt and say the look stays open", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
	if got := checkEvents(t, h, "LEGION-208"); got != 0 {
		t.Fatalf("processed check events = %d, want none: the refusal is written before the fact is applied", got)
	}
	if check := recordedCheck(t, h, "LEGION-208"); !check.Open() || !check.LookOpen || check.Looks != 2 {
		t.Fatalf("the check after the refusal = %+v, want it open at look 2 with the look open", check)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "no deploy carries the merge", Verdict: "pending", WakeAt: &checkWakeAt, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	want := intake.CheckReport{Issue: "LEGION-208", Claim: implementer.token, Look: 2, OpenedAt: checkOpenedAt, Verdict: "pending", Summary: "no deploy carries the merge", WakeAt: &checkWakeAt}
	if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
		t.Fatalf("the report sent again = %+v, want %+v", got, want)
	}
	if got := checkEvents(t, h, "LEGION-208"); got != 1 {
		t.Fatalf("processed check events = %d, want the recorded report's one", got)
	}
}

// A wake has no place on a report no look follows: a pass and a fail each close the check, and a
// pending on the check's last look closes it as not run. Each is refused CHECK_WAKE_UNEXPECTED
// with nothing recorded.
func TestACheckReportNamingAWakeWhereNoLookFollowsIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict string
		last    bool
	}{
		{name: "a pass", verdict: "pass"},
		{name: "a fail", verdict: "fail"},
		{name: "a pending on the last look", verdict: "pending", last: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, "LEGION-208", phase.Done)
			seedCheck(t, h, "LEGION-208", claim.RoleImplementer, false, tc.last)
			implementer := newCheckLookClaim(t, h, "LEGION-208", claim.RoleImplementer, 2)

			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: tc.verdict, WakeAt: &checkWakeAt, CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
				http.StatusBadRequest, "CHECK_WAKE_UNEXPECTED")
			if !strings.Contains(message, "wakeAt") {
				t.Fatalf("refusal of %s = %q, want it to name the field", tc.name, message)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none", got)
			}
			if got := checkEvents(t, h, "LEGION-208"); got != 0 {
				t.Fatalf("processed check events = %d, want none", got)
			}
		})
	}
}

// A report is the check's own role's: the role the check records when it opened
// (record.ProductionCheck.Role), which the project's setting decides, and no other role of the
// issue. Another role's report is refused CHECK_ROLE_MISMATCH, naming both roles, with nothing
// recorded and the record unchanged, and the same look's report from the check's own role is
// taken.
//
// The role is read before the look id, and no turn of the claim is read at all, so another
// role's report is refused for its role even when it gives the current look's id, which only
// the look's task gives and so no other role's session holds.
func TestACheckReportFromAnotherRoleIsRefusedAndTheChecksOwnRolesIsRecorded(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	seedCheck(t, h, "LEGION-208", claim.RoleTester, false, false)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	tester := newCheckLookClaim(t, h, "LEGION-208", claim.RoleTester, 2)
	before := recordedCheck(t, h, "LEGION-208")

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "looked", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}),
		http.StatusConflict, "CHECK_ROLE_MISMATCH")
	if !strings.Contains(message, "tester") || !strings.Contains(message, "implementer") {
		t.Fatalf("refusal = %q, want both roles named", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
	if got := recordedCheck(t, h, "LEGION-208"); !reflect.DeepEqual(got, before) {
		t.Fatalf("the check after another role's report = %+v, want it unchanged: %+v", got, before)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "driven in production", Verdict: "pass", CheckOpenedAt: &checkOpenedAt, LookID: checkLookID}))
	want := intake.CheckReport{Issue: "LEGION-208", Claim: tester.token, Look: 2, OpenedAt: checkOpenedAt, Verdict: "pass", Summary: "driven in production"}
	if got := lastCheckReport(t, facts); !sameCheckReport(got, want) {
		t.Fatalf("the check's own role's report = %+v, want %+v", got, want)
	}
}

// The commit is a phase completion's field, read once the grant is redeemed and the record says
// the call is one: an expired grant is refused before the missing commit is, a phase completion
// without a commit is still refused for it, and an implementer's verdict on a phase completion is
// still a field of the tester's and of a role of the deployment's alone.
func TestHandoffCompleteReadsTheCommitOnlyForAPhaseCompletionAfterTheGrant(t *testing.T) {
	now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), credential.New(func() time.Time { return now }), nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	expired := implementer.grant(t)
	now = now.Add(time.Minute)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: expired, Summary: "implemented"}), http.StatusForbidden, "GRANT_EXPIRED")
	now = now.Add(-time.Minute)

	if message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented"}), http.StatusBadRequest, "MISSING_FIELD"); message != "commit is required" {
		t.Fatalf("a phase completion naming no commit was refused with %q; want the field named", message)
	}
	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Verdict: "pending", Commit: headSHA}), http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none", got)
	}
}

func TestAMergersPhaseCompletionRequiresACommit(t *testing.T) {
	h, _, _ := statusHarness(t)
	merger := unreadMergeTaskHeldAtTheMerge(t, h, 1)
	before := mergerRetryStateOf(t, h, merger)
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged"}

	refused(t, h.complete(request), http.StatusBadRequest, "MISSING_FIELD")
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the refusal = %+v, want it unchanged: %+v", after, before)
	}

	request.GrantID = merger.grant(t)
	request.Commit = defectHead
	completion(t, h.complete(request))
	if row := phaseRowOf(t, h, statusRoot, claim.RoleMerger); row == nil || !row.Completed() || row.Claim != merger.token || row.HandoffCommit != defectHead {
		t.Fatalf("the merger's row = %+v, want the completion from %s at %s", row, merger.token, defectHead)
	}
	if got := recordedCompletions(t, h, claim.RoleMerger); got != 1 {
		t.Fatalf("recorded merger completions = %d, want 1", got)
	}
}

func TestHandoffCompleteRefusesAnUnrecordedIssue(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: "aabbcc"}), http.StatusNotFound, "ISSUE_NOT_FOUND")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("handoff facts = %#v, want none for an unrecorded issue", got)
	}
}

func TestHandoffCompleteRefusesExpiredAndRevokedGrants(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, credential.New(func() time.Time { return now }), nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	expired := implementer.grant(t)
	now = now.Add(time.Minute)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: expired, Summary: "implemented", Commit: "aabbcc"}), http.StatusForbidden, "GRANT_EXPIRED")

	now = now.Add(-time.Minute)
	grant := implementer.grant(t)
	written := implementer.report("implement", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "implemented", Commit: headSHA, Report: written}))
	// The same command's grant still authenticates a second call; the phase's dedupe answers it.
	refused(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "implemented", Commit: headSHA, Report: written}), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")

	implementer.replaceRegistration(t)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "implemented again", Commit: "ccddee", Report: implementer.report("implement", 2)}), http.StatusForbidden, "GRANT_REVOKED")
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("handoff facts = %#v, want only the completion made before the claim was replaced", got)
	}
}

// A completion the workflow refused while the child's tree lingered is recorded as processed under
// its key. Re-admission starts a new generation of the tree, raising the root's generation and the
// tree's run and no member's, and restarts the child's worker in the phase it stood in; the same
// completion there belongs to the new generation, so the key names the tree's run and the
// completion is applied rather than answered already received.
func TestHandoffCompleteAppliesAfterReadmissionTheCompletionALingeringTreeRefused(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, &intake.Refusal{Status: http.StatusConflict, Code: "TREE_LINGERING", Message: "the tree LEGION-208 is lingering after it left the workflow"})
	seedTree(t, h, "LEGION-208", "LEGION-209")
	// A worker's task carries its issue's run, and a claim serving no run is refused before the
	// workflow sees the completion, so the tree is at a run of its own (treeGeneration).
	planner := newLiveClaim(t, h, "LEGION-209", claim.RolePlanner)
	request := HandoffCompleteRequest{GrantID: planner.grant(t), Summary: "planned", Report: planner.report("plan", 1)}
	refused(t, h.complete(request), http.StatusConflict, "TREE_LINGERING")

	facts.mu.Lock()
	facts.refusal = nil
	facts.mu.Unlock()
	readmitRoot(t, h, "LEGION-208")
	request.GrantID = planner.grant(t)
	completion(t, h.complete(request))
	if got := facts.recorded(); len(got) != 2 {
		t.Fatalf("handoff facts = %#v, want the refused completion and the new generation's", got)
	}
}

// A worker told to wait replies WAITING and its turn ends, which retires the delivery. A notice
// then wakes it — Envoy starts that turn itself — and the completion it reports there is still the
// run's whose task it took: a tester waiting on CI, an implementer waiting on a review, a merger
// waiting on a person. So the claim keeps the run it is serving past the turn that ended, and
// only a claim that has taken no task at all is refused.
func TestHandoffCompleteAcceptsACompletionFromATurnNoDeliveryBacks(t *testing.T) {
	github := newHandoffGitHub(t)
	h, _ := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	// The WAITING turn ends; its delivery is retired with it.
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the waiting turn: %v", err)
	}
	if pending := machine.Claim().Pending; pending != nil {
		t.Fatalf("pending after the turn = %+v, want it retired", pending)
	}

	if recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}); recorder.Code != http.StatusOK {
		t.Fatalf("completion from a notice-started turn = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
}

// A completion of the run that is over is refused before any fact is applied, so nothing is
// recorded under its key: the retry at the same commit is refused the same way (never answered
// ALREADY_RECORDED, which would tell the worker it was received), and the new run's completion of
// the same phase at the same commit reaches the workflow.
func TestAStaleCompletionDoesNotTakeTheNewRunsKey(t *testing.T) {
	h := newHarness(t)
	github := newHandoffGitHub(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	facts := &factRecorder{}
	h.handoffs = &statusRecorder{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine, facts}, Dispatch: h.handoffs,
		Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	// The tester takes run 1's task, and the child is then re-entered at run 2 while it works.
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Phase: phase.Testing, Generation: 1, Status: "in_progress"})
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Phase: phase.Testing, Generation: 2, Status: "in_progress"})
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	ctx := context.Background()
	complete := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)})
	}

	// The worker is still on generation 1's task while the issue has moved to 2: refused, and the
	// same call again is refused the same way.
	for attempt := 1; attempt <= 2; attempt++ {
		refused(t, complete(), http.StatusConflict, "HANDOFF_STALE_GENERATION")
	}
	var stored int
	if err := h.store.Pool().QueryRow(ctx, "select count(*) from processed_events where event_id like 'handoff:LEGION-208:%'").Scan(&stored); err != nil {
		t.Fatalf("count the recorded completions: %v", err)
	}
	if stored != 0 {
		t.Fatalf("the stale completions left %d processed_events rows, want 0", stored)
	}
	// Generation 2's task is delivered and its turn starts; the same report is now the new run's.
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the stale run's turn: %v", err)
	}
	id := "outbox:99"
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "the task", ID: id, Generation: 2}); err != nil {
		t.Fatalf("deliver generation 2's task: %v", err)
	}
	// Queued but not yet started, generation 2's task is the one the refusal points the worker to.
	if message := refused(t, complete(), http.StatusConflict, "HANDOFF_STALE_GENERATION"); !strings.Contains(message, id) || !strings.Contains(message, "the same handoff_complete in its turn") {
		t.Fatalf("the refusal with generation 2's task queued = %q, want it to name %s and the same completion in that task's turn", message, id)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token, DeliveryID: id}); err != nil {
		t.Fatalf("start generation 2's turn: %v", err)
	}
	if recorder := complete(); recorder.Code != http.StatusOK {
		t.Fatalf("the new run's completion = %d, want 200; body %s", recorder.Code, recorder.Body)
	}

	var runs []uint64
	for _, fact := range facts.recorded() {
		if completion, ok := fact.(intake.HandoffComplete); ok {
			runs = append(runs, completion.Generation)
		}
	}
	if len(runs) != 1 || runs[0] != 2 {
		t.Fatalf("the workflow saw runs %v, want [2]", runs)
	}
}

// A pull request waiting to be merged that the merger sends back to the implementer with its own
// backward move is worked again in the same run, with the same claim. The key the route builds
// tells one implementing pass from the last by the pass count, so that move back has to open a
// pass of its own: otherwise the pass's completion would take the key of the pass before at the
// same count and be answered HANDOFF_ALREADY_RECORDED, which tells the worker it was received
// when nothing moved. Its completion is the new pass's, and moves the issue on to testing. The
// move back is no review, so it counts no review round; the pass it counts is the one the key is
// built on.
func TestAMoveBacksCompletionIsTheNewPassesAndNotTheLastOnes(t *testing.T) {
	github := newHandoffGitHub(t)
	// GitHub lists #42 at the head each pass pushed, the commit its completion reports.
	github.set(func(g *handoffGitHub) { g.pullHead = "head" })
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.handoffs = &statusRecorder{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: workflowCompletions(h, records, engine), Dispatch: h.handoffs,
		Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	h.recordIssue(issue)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208",
			Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	complete := func(commit, report string) *httptest.ResponseRecorder {
		t.Helper()
		return h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: commit, Report: report})
	}
	phaseNow := func() phase.Phase {
		t.Helper()
		var got phase.Phase
		if err := h.store.Pool().QueryRow(ctx, "select phase from issues where key = 'LEGION-208'").Scan(&got); err != nil {
			t.Fatalf("read the phase: %v", err)
		}
		return got
	}

	// The first pass's completion carries its report at its pushed head.
	first := implementer.report("implement", 1)
	if recorder := complete("head", first); recorder.Code != http.StatusOK || phaseNow() != phase.Testing {
		t.Fatalf("the first pass's completion = %d (%s), phase %s; want 200 and testing", recorder.Code, recorder.Body, phaseNow())
	}
	// Testing, review and retro pass; the issue stands in merging.
	issue.Phase, issue.Status = phase.Merging, "retro"
	h.recordIssue(issue)
	if result, err := intake.ApplyFact(ctx, h.store.Pool(), "api", "merger-move-back", intake.BackwardMove{Issue: "LEGION-208",
		Requester: claim.RoleMerger, To: phase.Implementing, Reason: "the head drops the migration"}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the merger's move back = %+v, %v", result.Refusal, err)
	}
	if got := phaseNow(); got != phase.Implementing {
		t.Fatalf("after the merger's move back the issue is in %s, want implementing", got)
	}
	// The implementer takes the move back's task, a task of the run it already serves.
	machine, ok := h.supervisor.Machine(implementer.token)
	if !ok {
		t.Fatal("no machine for the implementer")
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: implementer.token}); err != nil {
		t.Fatalf("end the first pass's turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: implementer.token, Task: "put the migration back", ID: "outbox:move-back", Generation: 1}); err != nil {
		t.Fatalf("deliver the move back's task: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: implementer.token, DeliveryID: "outbox:move-back"}); err != nil {
		t.Fatalf("start the move back's turn: %v", err)
	}

	// It fixes the head, pushes, and completes with the move back's report, which moves the issue
	// on.
	github.set(func(g *handoffGitHub) { g.pullHead = "fixed" })
	if recorder := complete("fixed", implementer.report("implement", 2)); recorder.Code != http.StatusOK || phaseNow() != phase.Testing {
		t.Fatalf("the move back's completion = %d (%s), phase %s; want 200 and testing", recorder.Code, recorder.Body, phaseNow())
	}
}

// The wait that follows a task's turn can be hours long — a tester on CI, a merger on a person —
// and a daemon restarted inside it rebuilds the machine from the store. The run the claim serves
// has to be there, or the completion the worker reports when a notice finally wakes it is refused
// by a daemon that has forgotten which run it was working.
func TestTheRunAClaimServesSurvivesARestart(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the task's turn: %v", err)
	}

	if restarted := h.supervisor.restart(t, tester.token); restarted.Claim().ServingGeneration != 1 {
		t.Fatalf("the rebuilt claim serves generation %d, want 1", restarted.Claim().ServingGeneration)
	}
	if recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}); recorder.Code != http.StatusOK {
		t.Fatalf("completion after the restart = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if completion := lastCompletion(t, facts); completion.Generation != 1 {
		t.Fatalf("completion generation = %d, want the run's 1", completion.Generation)
	}
}

// Oh My Pi's own agent_start names no prompt, and a turn's completion can reach the route before
// the machine has read any start that would confirm the task, so the claim holds its task
// acknowledged and unconfirmed. A worker on its first task has no earlier run to fall back on,
// and its completion would be refused; the task it holds is the only run it can be working, so
// that is what the completion is attributed to.
func TestACompletionFromATurnThatStartedLateNamesTheTaskTheWorkerHolds(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	session := "ses_tester_late"
	registration := h.registered(boot, session)
	tester := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: "LEGION-208", issue: "LEGION-208"}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	id := "outbox:42"
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "the task", ID: id, Generation: 1}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	// The prompt is acknowledged and its turn has not been read to start: should the wait for it
	// run out, the task is taken back keeping the mark, because the turn that has not started may
	// still be this task's, and the late start confirms it once it is read (supervise's
	// turnStarted). Until then the task is delivered and unconfirmed, which is the state this
	// completion arrives in.
	if err := machine.Handle(ctx, supervise.PromptAcked{Claim: token, Generation: machine.Claim().Generation, DeliveryID: id}); err != nil {
		t.Fatalf("acknowledge the prompt: %v", err)
	}
	// The wait for the turn is left armed: running out, it takes the task back keeping the mark and
	// the confirmation unset, which is the state the acknowledgement leaves too. The take-back
	// itself is driven below, with a clock this file fires (turnClock,
	// TestACompletionInALateTurnWithABusyResendIsAccepted).
	if p := machine.Claim().Pending; p == nil || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the acknowledgement = %+v, want it delivered and unconfirmed", p)
	}

	if recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}); recorder.Code != http.StatusOK {
		t.Fatalf("completion from the late turn = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if completion := lastCompletion(t, facts); completion.Generation != 1 {
		t.Fatalf("completion generation = %d, want the task's 1", completion.Generation)
	}
}

// turnClock is the route harness's still clock with timers a test fires: a test whose claim must
// see the wait for an acknowledged prompt's turn run out (supervise's TimerTurn, armed for the RPC
// timeout) fires the timers armed for that wait, and every other wait stays armed and never due,
// as stillClock leaves it. It is the daemon package's heldClock, cut down to that one use.
type turnClock struct {
	stillClock
	mu     sync.Mutex
	timers []*turnTimer
}

type turnTimer struct {
	clock *turnClock
	after time.Duration
	f     func()
	done  bool
}

func (c *turnClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &turnTimer{clock: c, after: d, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (t *turnTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	return true
}

// fire runs, once each, every timer armed for after that has neither fired nor been stopped, and
// reports how many it ran.
func (c *turnClock) fire(after time.Duration) int {
	c.mu.Lock()
	var due []*turnTimer
	for _, timer := range c.timers {
		if !timer.done && timer.after == after {
			timer.done = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.f()
	}
	return len(due)
}

// dispatch://INFRA-2947's case, which the specification makes R4's own acceptance
// (dispatch://INFRA-3276): a worker whose turn the daemon's task starts, and whose first call in
// it is handoff_complete, is accepted. The tester served an entry of its phase before this one, so
// the completion is the new task's only once the turn confirms that task. The task's prompt is
// acknowledged, Oh My Pi's pre-turn work outlasts the daemon's five-second wait, which takes the
// task back under its id, and the turn starts late; a re-send of the task lands while it runs.
// Before, the late start confirmed nothing and every completion was refused as the earlier task's
// (HANDOFF_STALE_ASSIGNMENT when the case was measured, HANDOFF_STALE_ENTRY since) until a
// relaunch. Now the start is matched to the first prompt, still outstanding (supervise's
// Machine.outstanding), and the re-send takes back nothing of that turn, whether the shim answers
// it from its record of the first prompt or the agent refuses it busy at its send.
func TestACompletionInALateTurnWithABusyResendIsAccepted(t *testing.T) {
	// Oh My Pi's busy answer as the stream hands it on: its words for the log, and the outcome the
	// stream minted from its code, which is all the daemon decides by.
	const busy = "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."
	for _, tc := range []struct {
		name string
		// resend is the re-send of the task under its id, landing in the late turn.
		resend func(t *testing.T, machine *supervise.Machine, token claim.Token, id string)
	}{
		{name: "the re-send refused at its send, after the turn's start", resend: func(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
			t.Helper()
			refusal := &stream.RefusedError{Claim: token, Command: shimwire.TypePrompt, Reason: busy, Outcome: runtime.OutcomeAgentBusy}
			if err := machine.Handle(context.Background(), supervise.PromptRefused{Claim: token, Generation: machine.Claim().Generation, DeliveryID: id, Err: refusal}); err != nil {
				t.Fatalf("refuse the re-send: %v", err)
			}
		}},
		{name: "the re-send answered from the shim's record, after the turn's start", resend: func(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
			t.Helper()
			if err := machine.Handle(context.Background(), supervise.PromptAcked{Claim: token, Generation: machine.Claim().Generation, DeliveryID: id}); err != nil {
				t.Fatalf("acknowledge the re-send: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			clock := &turnClock{}
			h.supervisor.deps.Clock = clock
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			machine, ok := h.supervisor.Machine(tester.token)
			if !ok {
				t.Fatal("no machine for the tester")
			}
			ctx := context.Background()
			// The tester worked an earlier entry, whose turn ended and retired its task.
			takeTask(t, h, tester.token, "outbox:41", "test the first head", 1, 1)
			if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatalf("end the earlier entry's turn: %v", err)
			}
			// The phase hands the tester its next entry, and the daemon sends its task.
			seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
			first := "outbox:42"
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "test the new head", ID: first, Generation: 1, Entry: 2}); err != nil {
				t.Fatalf("deliver the new entry's task: %v", err)
			}
			if err := machine.Handle(ctx, supervise.PromptAcked{Claim: tester.token, Generation: machine.Claim().Generation, DeliveryID: first}); err != nil {
				t.Fatalf("acknowledge the task's prompt: %v", err)
			}
			if fired := clock.fire(h.supervisor.deps.Timeouts.RPC); fired != 1 {
				t.Fatalf("fired %d waits for the prompt's turn, want the one its acknowledgement armed", fired)
			}
			resend := machine.Claim().Pending.ID
			if resend != first {
				t.Fatalf("pending after the wait ran out is %s, want the task waiting under its id %s", resend, first)
			}

			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token}); err != nil {
				t.Fatalf("start the task's late turn: %v", err)
			}
			tc.resend(t, machine, tester.token, resend)
			// The late turn confirmed the new entry's task, and the busy answer took none of that
			// back: that confirmation is what makes the completion the new task's.
			if p := machine.Claim().Pending; p == nil || p.ConfirmedAt.IsZero() || p.Entry != 2 {
				t.Fatalf("pending in the late turn after the busy re-send = %+v, want the new entry's task confirmed", p)
			}

			recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
				Report: tester.report("test", 1)})
			if recorder.Code != http.StatusOK {
				t.Fatalf("the completion from the late turn = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
		})
	}
}

// A task the agent refused is not a task it read, whichever way it refused. In a turn of its own
// ("Agent is already processing", the d9194522 sequence) it never saw this prompt; with no turn
// running (a provider answering "No API key found" before any turn began) the prompt did not run
// at all. Either way the refusal leaves the claim serving no run, and what becomes of a
// completion arriving in whatever turn follows is decided by the task the claim still holds
// rather than by the refusal: a task the route can place in the issue's current work — its own
// generation and its own phase — carries the run and the entry that completion is recorded
// against, and a claim holding anything else is refused HANDOFF_NO_RUN. The two refused cases
// here hold a task that names no phase, which places it in no phase's work; the third holds a
// task of the issue's own generation and phase, and the worker that went on and did that phase's
// work in the turn after the refusal is not made to lose it.
func TestACompletionInAForeignTurnIsNotTheRefusedTasksRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refusal   string
		turnFirst bool
		taskPhase phase.Phase
		accepted  bool
	}{
		{
			name:      "refused in a turn of the agent's own",
			refusal:   "Agent is already processing. Use steer() or followUp() to queue messages",
			turnFirst: true,
		},
		{name: "refused with no turn running", refusal: "No API key found for provider anthropic"},
		{
			name:      "refused in a turn of the agent's own, holding the issue's own phase's task",
			refusal:   "Agent is already processing. Use steer() or followUp() to queue messages",
			turnFirst: true,
			taskPhase: phase.Testing,
			accepted:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
				Phase: phase.Testing, Generation: 2, Status: "in_progress"})
			token, boot := h.launch("LEGION-208", claim.RoleTester)
			session := "ses_tester_foreign"
			registration := h.registered(boot, session)
			tester := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: "LEGION-208", issue: "LEGION-208"}
			machine, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatal("no machine for the tester")
			}
			ctx := context.Background()
			if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
				t.Fatalf("ready: %v", err)
			}
			// The claim has confirmed no task: run 1's prompt was acknowledged and its turn was
			// never seen. The child re-entered at run 2, whose task is delivered and acknowledged.
			// The phase the task names is the case's own: none, or the one the issue is in.
			second := "outbox:42"
			if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "run 2's task", ID: second, Generation: 2, Phase: tc.taskPhase}); err != nil {
				t.Fatalf("deliver run 2's task: %v", err)
			}
			if err := machine.Handle(ctx, supervise.PromptAcked{Claim: token, Generation: machine.Claim().Generation, DeliveryID: second}); err != nil {
				t.Fatalf("acknowledge run 2's prompt: %v", err)
			}
			// The busy refusal is the agent already being in a turn, so that turn starts first;
			// the provider's refusal arrives with no turn running at all, and the notice's turn —
			// the one the completion is reported from — starts after it.
			notice := func() {
				t.Helper()
				if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
					t.Fatalf("the notice's turn: %v", err)
				}
			}
			if tc.turnFirst {
				notice()
			}
			if err := machine.Handle(ctx, supervise.StreamLateRefusal{Claim: token, DeliveryID: second, Error: tc.refusal}); err != nil {
				t.Fatalf("refuse run 2's prompt: %v", err)
			}
			if !tc.turnFirst {
				notice()
			}

			request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}
			if !tc.accepted {
				refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NO_RUN")
				return
			}
			if recorder := h.complete(request); recorder.Code != http.StatusOK {
				t.Fatalf("the completion of the refused task's own run and phase = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			if completion := lastCompletion(t, facts); completion.Generation != 2 {
				t.Fatalf("the completion names generation %d, want the held task's 2", completion.Generation)
			}
		})
	}
}

// An operator's task belongs to no run: it carries no generation, and the operator asked for it
// whatever phase the issue is in. Running one must not cost the worker the run it is serving —
// before, the operator's task became the claim's run and the phase stayed open behind a worker
// whose every completion was refused.
func TestAnOperatorsTaskLeavesTheRunTheClaimIsServing(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	ctx := context.Background()
	// The run's task is worked and its turn ends; the run the claim serves is that one.
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the run's turn: %v", err)
	}
	// An operator's task runs and ends in between.
	operator := "outbox:operator"
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "say it again", ID: operator}); err != nil {
		t.Fatalf("deliver the operator's task: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token, DeliveryID: operator}); err != nil {
		t.Fatalf("start the operator's turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the operator's turn: %v", err)
	}

	if recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}); recorder.Code != http.StatusOK {
		t.Fatalf("completion after the operator's task = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if completion := lastCompletion(t, facts); completion.Generation != 1 {
		t.Fatalf("completion generation = %d, want the run's 1", completion.Generation)
	}
}

// A confirmation a busy refusal takes back names a turn the delivery never had: the pane was
// working something else, which is the sequence this branch saw live at `d9194522`. The next
// run's task has not been taken, so a completion arriving in that foreign turn is still the old
// run's — and the route refuses it as stale, rather than crediting the new run with a completion
// of a task nobody has read.
func TestATakenBackConfirmationDoesNotMoveTheRunTheClaimIsServing(t *testing.T) {
	github := newHandoffGitHub(t)
	h, facts := newHandoffHarness(t, github, nil, nil)
	// The tester served run 1, and the child is re-entered at run 2 once that turn ends.
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Phase: phase.Testing, Generation: 1, Status: "in_progress"})
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the first run's turn: %v", err)
	}
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
		Phase: phase.Testing, Generation: 2, Status: "in_progress"})
	// The next run's task is sent, a foreign turn confirms it, and the agent refuses it as busy.
	id := "outbox:99"
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "the next run's task", ID: id, Generation: 2}); err != nil {
		t.Fatalf("deliver the next run's task: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token, DeliveryID: id}); err != nil {
		t.Fatalf("start the foreign turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamLateRefusal{Claim: tester.token, DeliveryID: id,
		Error: "Agent is already processing. Use steer() or followUp() to queue messages"}); err != nil {
		t.Fatalf("refuse the task: %v", err)
	}
	if p := machine.Claim().Pending; p == nil || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending after the refusal = %+v, want it waiting unconfirmed", p)
	}

	// The completion is the old run's, so it is refused as stale before any fact is applied:
	// crediting the new run would accept a completion of a task the worker has not read. The
	// refusal points the worker to the new run's task, which it has not read yet.
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_GENERATION")
	if waiting := machine.Claim().Pending; !strings.Contains(message, "generation 1's") || !strings.Contains(message, waiting.ID) {
		t.Fatalf("the refusal = %q, want it to attribute the completion to run 1 and name the waiting task %s", message, waiting.ID)
	}
	if recorded := facts.recorded(); len(recorded) != 0 {
		t.Fatalf("the stale completion reached the workflow as %+v, want no fact", recorded)
	}
}

// A claim that has taken no task cannot say which run a completion belongs to: an operator
// running the command by hand, or a worker that never confirmed a delivery. The route sends such a
// completion to the workflow core with no run and what the claim holds, and the core's refusal is
// the answer: HANDOFF_NO_RUN, naming what the claim holds, with no handoff record written and the
// completion's key left unspent, so the same completion in the turn of the issue's own task is
// taken. The route itself refuses no completion for its run, so a server with no runner answers it
// otherwise.
func TestTheWorkflowCoreRefusesACompletionFromAClaimThatTookNoTask(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	session := "ses_tester_untasked"
	registration := h.registered(boot, session)
	untasked := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: "LEGION-208", issue: "LEGION-208"}

	held := "this claim holds no task at all, and LEGION-208 is on generation 1 in testing"
	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: untasked.grant(t), Summary: "tests pass", Verdict: "pass", Commit: headSHA,
		Report: untasked.report("test", 1)}), http.StatusConflict, "HANDOFF_NO_RUN", noRunRefusal("LEGION-208", 1, phase.Testing, held))
	if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
		t.Fatalf("%d tester completions are recorded as processed, want none: the core leaves its refusal of no run unspent", got)
	}
	if written := h.handoffs.written; len(written) != 0 {
		t.Fatalf("the daemon wrote the handoff records %+v, want none for a completion of no run", written)
	}
	assertIssuePhase(t, h, phase.Testing)
}

// untaskedClaim launches role's claim on issue and registers its session, with no task delivered
// and no turn started: a worker that has served no run (Claim.ServingRun answers 0, and
// ServingEntry 0).
func untaskedClaim(t *testing.T, h *harness, issue string, role claim.Role) liveClaim {
	t.Helper()
	token, boot := h.launch(issue, role)
	session := "ses_" + string(role) + "_" + issue
	registration := h.registered(boot, session)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	return liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
}

// holdingTask hands c the task and leaves it holding it: the prompt is never acknowledged and no
// turn confirms it. That is the state a lost prompt, a busy refusal, a late refusal or a failed
// adoption leaves behind, and the one the completion route takes the run and the entry from
// — a claim that has served no older work answers for the task it holds (supervise's serving,
// rule 3), which is what these tests are about, so the held task's own run and entry are
// what the claim serves here.
func holdingTask(t *testing.T, h *harness, c liveClaim, task supervise.RequestDeliver) {
	t.Helper()
	machine, ok := h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	task.Claim = c.token
	if err := machine.Handle(context.Background(), task); err != nil {
		t.Fatalf("deliver %s to %s: %v", task.ID, c.token, err)
	}
	held := machine.Claim()
	if held.Pending == nil || !held.Pending.DeliveredAt.IsZero() || !held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the pending task = %+v, want it held unacknowledged and unconfirmed", held.Pending)
	}
	if run, entry := held.ServingRun(), held.ServingEntry(held.Role); run != task.Generation || entry != task.Entry {
		t.Fatalf("the claim serves run %d and entry %d, want the held task's %d and %d", run, entry, task.Generation, task.Entry)
	}
}

// A worker whose task was sent and never acknowledged — a lost prompt, a refusal the agent made
// in a turn of its own, an adoption that failed — does the phase's work anyway, in whatever turn
// follows, and its claim serves no run to attribute the completion to. Refusing it costs the
// issue a phase for nothing, so the route takes the run and the entry from the task the
// claim is holding when that task is the issue's own current generation and phase: the completion
// is recorded against that task's run, not refused and not credited to some other one. The
// entry it adopts with the run is what
// TestHandoffCompleteHoldsAnAdoptedRunToTheHeldTasksOwnEntry pins.
func TestHandoffCompleteAdoptsTheRunOfTheTaskTheClaimIsHolding(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
	tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
	holdingTask(t, h, tester, supervise.RequestDeliver{
		Task: "test LEGION-208", ID: "outbox:77", Generation: 1, Phase: phase.Testing, Entry: 1})

	if recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}); recorder.Code != http.StatusOK {
		t.Fatalf("the completion of the held task = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if completion := lastCompletion(t, facts); completion.Generation != 1 {
		t.Fatalf("the completion names generation %d, want the held task's 1", completion.Generation)
	}
}

// The fallback is only as wide as the state it was written for: the task the claim holds has to
// be the issue's own current generation and its own current phase, and at step the role of the
// selected task's current place. A claim holding no task, one of a run the issue has left, one of
// another phase, or one of a step its role does not run is still refused HANDOFF_NO_RUN with
// nothing recorded, and the refusal says what the claim holds — naming the run or the phase of
// the task when it holds one — that nothing was recorded, and what the worker does next, as the
// HANDOFF_NO_RUN refusal itself tells it (noRunCompletion): never the work again, never a second
// handoff.
func TestHandoffCompleteRefusesTheCompletionNoTaskOfTheIssuesOwnWorkBacks(t *testing.T) {
	for _, tc := range []struct {
		name       string
		at         phase.Phase
		role       claim.Role
		generation uint64
		pending    *supervise.RequestDeliver
		// confirmed is whether a turn confirmed the held delivery, as the turn that reads it does.
		confirmed bool
		says      []string
	}{
		{
			name: "no task at all", at: phase.Testing, role: claim.RoleTester, generation: 1,
			says: []string{"this claim holds no task at all, and LEGION-208 is on generation 1 in testing"},
		},
		{
			// The relaunched tester holds only the daemon's own delivery of its relaunch's record
			// (supervise's queueRelaunch), which carries no work of the issue's.
			name: "the daemon's own delivery of a relaunch's record", at: phase.Testing, role: claim.RoleTester, generation: 1,
			pending: &supervise.RequestDeliver{Task: "Your previous process ended because its pod was replaced.", ID: "relaunch:WORD"},
			says:    []string{"this claim holds no task, only the daemon's own delivery of what its relaunch ended (relaunch:WORD), and LEGION-208 is on generation 1 in testing"},
		},
		{
			// The same delivery confirmed by the turn that read it: the claim still serves no run,
			// since the delivery carries none, and the reason is still what the claim holds.
			name: "the daemon's own delivery of a relaunch's record, confirmed by its turn", at: phase.Testing, role: claim.RoleTester, generation: 1,
			pending:   &supervise.RequestDeliver{Task: "Your previous process ended because its pod was replaced.", ID: "relaunch:WORD"},
			confirmed: true,
			says:      []string{"this claim holds no task, only the daemon's own delivery of what its relaunch ended (relaunch:WORD), and LEGION-208 is on generation 1 in testing"},
		},
		{
			// An operator's own task the agent's turn confirmed: it carries no run, so the claim
			// serves none, and the refusal says what the task is rather than giving no reason.
			name: "an operator's own task, confirmed by its turn", at: phase.Testing, role: claim.RoleTester, generation: 1,
			pending:   &supervise.RequestDeliver{Task: "look at the flaky test", ID: "operator:77"},
			confirmed: true,
			says:      []string{"the task this claim holds (operator:77) is no run's (an operator's own task carries no generation), and LEGION-208 is on generation 1"},
		},
		{
			// The tester's task of run 1 was never read; the child was re-admitted and the issue
			// is on run 2, whose testing task has not reached this claim.
			name: "a task of the run the issue has left", at: phase.Testing, role: claim.RoleTester, generation: 2,
			pending: &supervise.RequestDeliver{Task: "test run 1", ID: "outbox:77", Generation: 1, Phase: phase.Testing},
			says:    []string{"the task this claim holds (outbox:77) is generation 1's, and LEGION-208 is on generation 2"},
		},
		{
			// The implementer's implementing task was never read, the issue went on without it
			// and came back to the same role in retro: the task it holds is the other phase's.
			name: "a task of another phase", at: phase.Retro, role: claim.RoleImplementer, generation: 1,
			pending: &supervise.RequestDeliver{Task: "implement LEGION-208", ID: "outbox:77", Generation: 1, Phase: phase.Implementing},
			says:    []string{"the task this claim holds (outbox:77) is the implementing phase's, and LEGION-208 is in retro"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", tc.at)
			if tc.generation != 1 {
				setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Generation = tc.generation })
			}
			worker := untaskedClaim(t, h, "LEGION-208", tc.role)
			if tc.pending != nil {
				holdingTask(t, h, worker, *tc.pending)
			}
			if tc.confirmed {
				machine, _ := h.supervisor.Machine(worker.token)
				if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: worker.token, DeliveryID: tc.pending.ID}); err != nil {
					t.Fatalf("start the turn of %s: %v", tc.pending.ID, err)
				}
				if held := machine.Claim().Pending; held == nil || held.ConfirmedAt.IsZero() {
					t.Fatalf("the pending delivery = %+v, want it confirmed by its turn", held)
				}
			}
			request := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "the work is done", Commit: headSHA}
			if tc.role == claim.RoleTester {
				request = HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "tests pass", Verdict: "pass",
					Report: worker.report("test", 1)}
			}

			message := refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NO_RUN")
			if strings.Contains(message, ": ;") {
				t.Fatalf("the refusal = %q, want it to give its reason", message)
			}
			for _, want := range append(tc.says,
				"nothing was recorded",
				"Push nothing further, end this turn without completing and tell the architect",
				fmt.Sprintf("if the daemon queues this claim a generation-%d %s task", tc.generation, tc.at),
				"call the same handoff_complete in that task's turn, and never redo the work or write a second handoff") {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal = %q, want it to say %q", message, want)
				}
			}
			if got := recordedCompletions(t, h, tc.role); got != 0 {
				t.Fatalf("%d %s completions are recorded after the refusal, want none: the core's refusal of no run spends no key", got, tc.role)
			}
		})
	}
}

// The run adopted from the held task never buys that task's completion past the entry fence: the
// tester's first testing task was lost, CI went red while it worked, and the issue came back to
// testing on a second entry its row already names — which the claim cannot be given, since a
// second delivery is refused while the first is pending. So the completion is the earlier
// entry's, and the route reads the entry from the very task it took the run from. Without that,
// the fence would compare the row against the 0 a claim serving no run answers, stop comparing
// for every completion this fallback admits, and take the next testing phase's completion from
// the turn before it.
func TestHandoffCompleteHoldsAnAdoptedRunToTheHeldTasksOwnEntry(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := untaskedClaim(t, h, "LEGION-208", claim.RoleTester)
	holdingTask(t, h, tester, supervise.RequestDeliver{
		Task: "test LEGION-208", ID: "outbox:77", Generation: 1, Phase: phase.Testing, Entry: 1})

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	for _, want := range []string{
		"LEGION-208 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on",
		"nothing was recorded",
		"The daemon has queued the task of the entry the phase is on to this claim, and it comes as your next prompt",
		"complete it with a report of its own, never this completion's report, commit or verdict",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	if !strings.HasSuffix(message, ". "+coreworkflow.StaleEntryInstruction) {
		t.Fatalf("the refusal = %q, want it to end with %q", message, coreworkflow.StaleEntryInstruction)
	}
	if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
		t.Fatalf("%d tester completions are recorded after the refusal, want none", got)
	}
}

// The run a completion belongs to is the run of the task the worker is working, and the daemon
// reads it from the delivery that turn confirmed rather than from the pane: a live worker is
// handed the next run's task without being relaunched, so its own environment still names the run
// it was launched for. The route refuses a completion attributed to a run the issue has left, and
// its refusal names that run; the engine's own guard (TestACompletionFromAnInterruptedRunIsRefused)
// covers an issue that moves between the route's read and the fact's transaction.
func TestHandoffCompleteCarriesTheRunOfTheTaskBeingWorked(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delivered uint64
		relaunch  bool
	}{
		{name: "the task of the run the issue is on", delivered: 2},
		{name: "the task of the run that is over", delivered: 1},
		{name: "a worker relaunched inside one run", delivered: 2, relaunch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivered := tc.delivered
			github := newHandoffGitHub(t)
			h, facts := newHandoffHarness(t, github, nil, nil)
			h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject, Title: "LEGION-208",
				Phase: phase.Testing, Generation: 2, Status: "in_progress"})
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			machine, ok := h.supervisor.Machine(tester.token)
			if !ok {
				t.Fatal("no machine for the tester")
			}
			// The pane keeps working; only the task it holds changes.
			if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatalf("end the first turn: %v", err)
			}
			id := "outbox:99"
			if err := machine.Handle(context.Background(), supervise.RequestDeliver{Claim: tester.token, Task: "the task", ID: id, Generation: delivered}); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: tester.token, DeliveryID: id}); err != nil {
				t.Fatalf("start the turn: %v", err)
			}
			if tc.relaunch {
				// The claim's own launch counter moves — a crash relaunch, a resume — while the
				// run it is serving does not. A suspension is held for the agent's turn, so the turn
				// ends first.
				if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
					t.Fatalf("end the turn: %v", err)
				}
				if err := machine.Handle(context.Background(), supervise.RequestSuspend{Claim: tester.token, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("suspend: %v", err)
				}
				if err := machine.Handle(context.Background(), supervise.RequestResume{Claim: tester.token, By: supervise.SuspendedByOperator}); err != nil {
					t.Fatalf("resume: %v", err)
				}
				// The relaunched pane registers its session again, which is what revokes the old
				// grants; the run the claim is serving is not a property of the process.
				tester.replaceRegistration(t)
			}

			request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}
			if delivered != 2 {
				// A completion attributed to the run that is over is refused before the workflow.
				if message := refused(t, h.complete(request), http.StatusConflict, "HANDOFF_STALE_GENERATION"); !strings.Contains(message, fmt.Sprintf("generation %d's", delivered)) {
					t.Fatalf("the refusal = %q, want it to attribute the completion to run %d", message, delivered)
				}
				return
			}
			if recorder := h.complete(request); recorder.Code != http.StatusOK {
				t.Fatalf("handoff = %d; body %s", recorder.Code, recorder.Body)
			}
			if completion := lastCompletion(t, facts); completion.Generation != delivered {
				t.Fatalf("the completion names generation %d, want the delivery's %d", completion.Generation, delivered)
			}
		})
	}
}

// Two claims of one issue can hold the tester's role: key a's agent, `…-implementer`, on the
// tester's step, and the tester's own claim. The same report from each is a completion of its own,
// so the two take two keys, and the workflow's refusal of the one, recorded under its key, never
// answers the other's completion HANDOFF_ALREADY_RECORDED. The role's own claim, and a grant that
// names no claim, keep the key a completion had before.
func TestTwoClaimsOfOneRoleCompleteUnderKeysOfTheirOwn(t *testing.T) {
	keyed := credential.Grant{Issue: "LEGION-209", Role: claim.RoleTester, Claim: "legion-legion-legion-209-implementer"}
	own := credential.Grant{Issue: "LEGION-209", Role: claim.RoleTester, Claim: "legion-legion-legion-209-tester"}
	if completionWho(keyed) == completionWho(own) {
		t.Fatalf("key a's agent and the tester's own claim both complete as %q, want a key each", completionWho(own))
	}
	for _, grant := range []credential.Grant{own, {Issue: "LEGION-209", Role: claim.RoleTester}} {
		if got := completionWho(grant); got != "tester" {
			t.Fatalf("the claim %q of the tester completes as %q, want the key it had, tester", grant.Claim, got)
		}
	}
	if got := completionWho(keyed); got != "tester@implementer" {
		t.Fatalf("key a's agent completes as %q, want tester@implementer", got)
	}
}

func TestTheCompletionLineNamesTookAndTheStartedRole(t *testing.T) {
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		role    claim.Role
		word    string
		started claim.Role
		child   bool
		refused bool
	}{
		{name: "the planner queues the implementer", at: phase.Planning, role: claim.RolePlanner, word: "plan", started: claim.RoleImplementer},
		{name: "a refusal", at: phase.Planning, role: claim.RolePlanner, word: "plan", refused: true},
		{name: "a review round still waits", at: phase.Reviewing, role: claim.RoleReviewer, word: "review"},
		{name: "a child's architect revives", at: phase.Reviewing, role: claim.RoleReviewer, word: "review", child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs testlog.Buffer
			h := newHarness(t)
			h.handoffs = &statusRecorder{}
			records, engine := record.NewStore(), handoffEngine()
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Steps: config.DesignGateRootIssues.Steps(), Supervisor: h.supervisor, BootTokens: h.tokens,
				Project: testProject, OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil),
				Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: h.handoffs,
				Completions: workflowCompletions(h, records, engine), Log: slog.New(slog.NewJSONHandler(&logs, nil)),
			}).Handler
			const key = "LEGION-208"
			seedIssueAt(t, h, key, tc.at)
			if tc.at == phase.Reviewing {
				seedPullRequest(t, h, key, headSHA)
			}
			if tc.child {
				seedIssueAt(t, h, "LEGION-207", phase.Implementing)
				if _, err := h.store.Pool().Exec(t.Context(), "update issues set tree = 'LEGION-207', parent = 'LEGION-207' where key = $1", key); err != nil {
					t.Fatal(err)
				}
				architect := newLiveClaim(t, h, key, claim.RoleArchitect)
				if _, err := h.store.Pool().Exec(t.Context(), "update claims set state = 'failed' where token = $1", string(architect.token)); err != nil {
					t.Fatal(err)
				}
				seedApproval(t, h, key, headSHA)
			}
			worker := newLiveClaim(t, h, key, tc.role)
			req := HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "completed", Report: worker.report(tc.word, 1)}
			if tc.refused {
				req.Ready = new(true)
			}
			began := time.Now()
			answer := h.complete(req)
			elapsed := time.Since(began)
			if tc.refused {
				refused(t, answer, http.StatusBadRequest, "READY_RETIRED")
			} else {
				body := answer.Body.String()
				completion(t, answer)
				if strings.TrimSpace(body) != "{}" {
					t.Fatalf("completion body changed: %s", body)
				}
			}
			var line map[string]any
			for _, raw := range strings.Split(logs.String(), "\n") {
				var candidate map[string]any
				if json.Unmarshal([]byte(raw), &candidate) == nil && candidate["msg"] == "api: handoff completion answered" {
					if line != nil {
						t.Fatal("more than one completion answer line")
					}
					line = candidate
				}
			}
			took, hasTook := line["took"].(float64)
			started, hasStarted := line["started"].(string)
			if !hasTook || took <= 0 || took > float64(elapsed) || !hasStarted || started != string(tc.started) {
				t.Fatalf("completion line = %v, want took in (0, %d] nanoseconds and started %q", line, elapsed, tc.started)
			}
		})
	}
}
