//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// JoinedInputRig is one issue whose joined task merges inputs that each passed on a pull request of
// its own, over a real Git origin. The joined reads (JoinedComponentPreserved) compare that origin.
// The gate's forward-merge worker is absent, so a forward-merge read never answers.
type JoinedInputRig struct {
	TaskSettlementFixture
	H         *mergewindowtest.Harness
	Work      string
	Base      string
	Deps      core.Deps
	Transport *apitest.JoinedContentGitTransport
}

func NewJoinedInputRigOn(t *testing.T, rig TaskWorkflowRig) JoinedInputRig {
	t.Helper()
	f := TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	f.ServeRepositoryRead(mergewindowtest.Repo)
	SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), mergewindowtest.Repo)
	h := mergewindowtest.NewHarness(t, f.Database)
	work := h.Origin.Clone(t)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	deps.ConflictWorker = nil
	owner, name, _ := strings.Cut(mergewindowtest.Repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	return JoinedInputRig{TaskSettlementFixture: f, H: h, Work: work, Base: h.Origin.SHA("main"), Deps: deps, Transport: transport}
}

func (r JoinedInputRig) Git(t *testing.T, args ...string) string {
	t.Helper()
	return r.H.Origin.Git(t, r.Work, args...)
}

func (r JoinedInputRig) Commit(t *testing.T, parent, message string, files map[string]string) string {
	t.Helper()
	return r.H.Origin.Commit(t, r.Work, parent, message, files)
}

// Contains reports whether commit is an ancestor of head in the origin.
func (r JoinedInputRig) Contains(t *testing.T, head, commit string) bool {
	t.Helper()
	return r.Git(t, "merge-base", commit, head) == commit
}

// Open pushes head to branch and opens pull request number from it into main.
func (r JoinedInputRig) Open(t *testing.T, number int, branch, head string) {
	t.Helper()
	r.Git(t, "push", "--quiet", "origin", head+":refs/heads/"+branch)
	r.H.Open(number, r.Issue.Key, head, branch, "main")
	r.ServeTaskPullIdentity(mergewindowtest.Repo, number)
	apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, number)
}

// Run takes task, binds its launch to head on pull request number and reports a pass at head.
func (r JoinedInputRig) Run(t *testing.T, task, session, head string, number int, body string) report.Receipt {
	t.Helper()
	attempt := r.Take(t, task, r.Team)
	worker := r.Worker(t, session)
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm "+task+" at its exact head", r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
		"team_run": r.Team, "session": session, "agent_key": session, "binding_id": binding,
		"repository": mergewindowtest.Repo, "pull_request": number, "revision": head,
		"readiness_revision": r.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return r.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
}

// WriteFact records GitHub's fact about pull request number as the intake does: its state, and its
// merge commit when merge is not empty. The time is the database's clock, so the fact is newer than
// every fact before it.
func (r JoinedInputRig) WriteFact(t *testing.T, number int, branch, head, state, merge string) {
	t.Helper()
	r.WriteFactAt(t, number, branch, head, state, merge, r.Clock(t))
}

// Clock reads the database's time.
func (r JoinedInputRig) Clock(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// WriteFactAt is WriteFact for a fact of a named time.
func (r JoinedInputRig) WriteFactAt(t *testing.T, number int, branch, head, state, merge string, at time.Time) {
	t.Helper()
	fact := delivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main",
		PullRepositoryID: mergewindowtest.RepositoryID, PullRequestID: mergewindowtest.PullRequestID(number),
		IssueKey: &r.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: mergewindowtest.Repo,
		State: state, EventAt: &at, CheckedAt: &at,
	}
	if merge != "" {
		fact.MergeCommitSHA, fact.MergedAt = merge, &at
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, fact); err != nil {
		t.Fatalf("record pull request #%d %s at %s: %v", number, state, head, err)
	}
	apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, number)
}

// MergeCarries returns, sorted, the receipts the issue's merged pull request number carries at head
// from a post-merge proof: plain carry rows, with no joined scope, whose base is the merge commit.
func (r JoinedInputRig) MergeCarries(t *testing.T, number int, head, merge string) []string {
	t.Helper()
	var receipts []string
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(receipt_id::text order by receipt_id::text), '{}')
		from workflow_task_carried_heads
		where issue_key = $1 and repository = lower($2) and pull_request = $3 and base_ref = 'main'
		  and head_sha = $4 and base_sha = $5 and joined_scopes is null and not joined_withdrawn`,
		r.Issue.Key, mergewindowtest.Repo, number, head, merge).Scan(&receipts); err != nil {
		t.Fatalf("read the carry of #%d at %s: %v", number, head, err)
	}
	return receipts
}
