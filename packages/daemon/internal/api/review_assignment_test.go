package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// reviewAssignRoute is the route an architect assigns its tree's reviewer a pull request on.
const reviewAssignRoute = "/legion/v1/reviews/assign"

// The heads GitHub's stand-in answers, pull request 42 at sideHead and 43 at nextSideHead, and a
// head it answers for neither.
const (
	sideHead     = "51de000000000000000000000000000000000042"
	nextSideHead = "51de000000000000000000000000000000000043"
	movedOnHead  = "51de0000000000000000000000000000000000ff"
)

// reviewAssignGitHub answers acme/widgets' pull requests 42 and 43 at their heads, and the pull
// requests the harness's records name (50 and 51), acme/gadgets' 42 and the fork pull requests 44
// (its head in outsider/widgets) and 45 (its head in a fork GitHub no longer has) at sideHead, so
// that only the route's own checks refuse those; each to the review App's token for acme alone
// (handoffTokens' lease), and every other request with a 404. Every other head lives in the base
// repository. It runs during, where it is not nil, once, inside the first read it answers: after
// the route's checks of the record, before its write.
func reviewAssignGitHub(t *testing.T, during func()) string {
	t.Helper()
	var once sync.Once
	heads := map[string]string{"/repos/acme/widgets/pulls/42": sideHead, "/repos/acme/widgets/pulls/43": nextSideHead,
		"/repos/acme/widgets/pulls/50": sideHead, "/repos/acme/widgets/pulls/51": sideHead, "/repos/acme/gadgets/pulls/42": sideHead,
		"/repos/acme/widgets/pulls/44": sideHead, "/repos/acme/widgets/pulls/45": sideHead}
	forks := map[string]string{"/repos/acme/widgets/pulls/44": `{"full_name":"outsider/widgets"}`, "/repos/acme/widgets/pulls/45": "null"}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head, known := heads[r.URL.Path]
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method != http.MethodGet || !known || !bearer || token != string(appauth.Review)+"-token-for-acme" {
			http.NotFound(w, r)
			return
		}
		if during != nil {
			once.Do(during)
		}
		base, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls/")
		headRepo, fork := forks[r.URL.Path]
		if !fork {
			headRepo = fmt.Sprintf(`{"full_name":%q}`, base)
		}
		number := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"number":%s,"state":"open","head":{"sha":%q,"repo":%s},"base":{"ref":"main","repo":{"full_name":%q}}}`, number, head, headRepo, base)
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// newReviewAssignHarness is a server over the tree LEGION-208 with its child LEGION-209, whose
// root records its own pull request 50 of acme/widgets and whose child links pull request 51 of
// it, and whose GitHub is reviewAssignGitHub.
func newReviewAssignHarness(t *testing.T) *harness {
	t.Helper()
	return newReviewAssignHarnessDuring(t, nil)
}

// newReviewAssignHarnessDuring is newReviewAssignHarness whose GitHub runs during with the
// harness's pool, once, inside the route's GitHub read (reviewAssignGitHub).
func newReviewAssignHarnessDuring(t *testing.T, during func(pool *store.Pool)) *harness {
	t.Helper()
	return reviewAssignHarness(t, during, context.Background())
}

// newReviewAssignHarnessStopping is newReviewAssignHarness whose daemon's stop is stopping
// (Options.Stopping): the test begins the stop by cancelling it.
func newReviewAssignHarnessStopping(t *testing.T, stopping context.Context) *harness {
	t.Helper()
	return reviewAssignHarness(t, nil, stopping)
}

// reviewAssignHarness is newReviewAssignHarness whose GitHub runs during, where it is not nil, and
// whose daemon's stop is stopping.
func reviewAssignHarness(t *testing.T, during func(pool *store.Pool), stopping context.Context) *harness {
	t.Helper()
	h := newHarness(t)
	var hook func()
	if during != nil {
		hook = func() { during(h.store.Pool()) }
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(),
		Record: record.NewStore(), Tokens: handoffTokens{}, GitHubAPI: reviewAssignGitHub(t, hook), Stopping: stopping,
		Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	seedTree(t, h, "LEGION-208", "LEGION-209")
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 50, Branch: "legion/LEGION-208", HeadSHA: strings.Repeat("5", 40), Failing: []string{}, Generation: 1}); err != nil {
			return err
		}
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-209", []record.PullRequestLink{{Repo: "acme/widgets", Number: 51}})
	}); err != nil {
		t.Fatalf("record the tree's pull requests: %v", err)
	}
	return h
}

// reviewAssignmentOf is issue's assignment as the record holds it, nil where it holds none.
func reviewAssignmentOf(t *testing.T, h *harness, issue string) *record.ReviewAssignment {
	t.Helper()
	var assigned *record.ReviewAssignment
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		assigned, err = record.NewStore().ReviewAssignmentOf(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("read the review assignment of %s: %v", issue, err)
	}
	return assigned
}

// An architect of the reviewer's tree assigns the reviewer a pull request of the issue's
// repository at a head GitHub answers for it, and a second assignment replaces the first. The
// reviewer's own grant and an architect of another tree are refused, and so is a pull request a
// record names, a head that is no full commit ID or that GitHub does not answer, a pull request
// GitHub does not know, another repository, and a request that names no pull request: each refusal
// records nothing, so the assignment standing is the last one taken.
func TestAnArchitectOfTheTreeAssignsItsReviewerAPullRequest(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func(grant string, body map[string]any) *httptest.ResponseRecorder {
		request := map[string]any{"grantId": grant, "issue": "LEGION-209", "repo": "acme/widgets", "pullRequest": 42, "head": sideHead}
		for key, value := range body {
			if value == nil {
				delete(request, key)
			} else {
				request[key] = value
			}
		}
		return h.request(http.MethodPost, reviewAssignRoute, request, nil)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
		t.Fatalf("LEGION-209's assignment before any = %+v, want none", got)
	}

	recorder := assign(architect.grant(t), nil)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("the tree architect's assignment = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	got := reviewAssignmentOf(t, h, "LEGION-209")
	if got == nil || got.Repo != "acme/widgets" || got.Number != 42 || got.Head != sideHead || got.AssignedBy != string(architect.token) || got.AssignedAt.IsZero() {
		t.Fatalf("LEGION-209's assignment = %+v, want acme/widgets#42 at %s by %s", got, sideHead, architect.token)
	}
	recorder = assign(architect.grant(t), map[string]any{"pullRequest": 43, "head": nextSideHead})
	if recorder.Code != http.StatusOK {
		t.Fatalf("the second assignment = %d %s, want 200", recorder.Code, recorder.Body)
	}
	standing := reviewAssignmentOf(t, h, "LEGION-209")
	if standing == nil || standing.Number != 43 || standing.Head != nextSideHead {
		t.Fatalf("LEGION-209's assignment after the second = %+v, want acme/widgets#43 at %s", standing, nextSideHead)
	}

	reviewer := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleReviewer)
	foreign := newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)
	for _, tc := range []struct {
		name   string
		grant  func() string
		body   map[string]any
		status int
		code   string
	}{
		{name: "the reviewer's own grant", grant: func() string { return reviewer.grant(t) }, status: http.StatusForbidden, code: "ARCHITECT_REQUIRED"},
		{name: "an architect of another tree", grant: func() string { return foreign.grant(t) }, status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE"},
		{name: "a pull request an issue records", body: map[string]any{"pullRequest": 50}, status: http.StatusConflict, code: "PULL_REQUEST_RECORDED"},
		{name: "a pull request an issue links", body: map[string]any{"pullRequest": 51}, status: http.StatusConflict, code: "PULL_REQUEST_RECORDED"},
		{name: "a short head", body: map[string]any{"head": sideHead[:12]}, status: http.StatusBadRequest, code: "INVALID_HEAD"},
		{name: "a head GitHub does not answer", body: map[string]any{"head": movedOnHead}, status: http.StatusConflict, code: "HEAD_NOT_CURRENT"},
		{name: "a pull request GitHub does not know", body: map[string]any{"pullRequest": 77}, status: http.StatusNotFound, code: "PULL_REQUEST_NOT_FOUND"},
		{name: "another repository", body: map[string]any{"repo": "acme/gadgets"}, status: http.StatusConflict, code: "REVIEW_REPOSITORY_MISMATCH"},
		{name: "a pull request from a fork", body: map[string]any{"pullRequest": 44}, status: http.StatusConflict, code: "PULL_REQUEST_FROM_FORK"},
		{name: "a pull request from a fork GitHub no longer has", body: map[string]any{"pullRequest": 45}, status: http.StatusConflict, code: "PULL_REQUEST_FROM_FORK"},
		{name: "no pull request", body: map[string]any{"pullRequest": 0}, status: http.StatusBadRequest, code: "INVALID_PULL_REQUEST"},
		{name: "no head", body: map[string]any{"head": nil}, status: http.StatusBadRequest, code: "MISSING_FIELD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := architect.grant(t)
			if tc.grant != nil {
				grant = tc.grant()
			}
			refused(t, assign(grant, tc.body), tc.status, tc.code)
			if got := reviewAssignmentOf(t, h, "LEGION-209"); !reflect.DeepEqual(got, standing) {
				t.Fatalf("LEGION-209's assignment after the refusal of %s = %+v, want the one standing, %+v", tc.name, got, standing)
			}
		})
	}
}

// An issue whose own pull request is open is refused an assignment, naming that pull request: its
// reviewer reviews its own pull request, which every launch reads first. Once that pull request
// merged, the issue's reviewer takes an assignment, which its launch reads before the merged row.
func TestAnAssignmentIsRefusedWhileTheIssuesOwnPullRequestIsOpen(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	}
	recorder := assign()
	body := recorder.Body.String()
	refused(t, recorder, http.StatusConflict, "OWN_PULL_REQUEST_OPEN")
	if !strings.Contains(body, "acme/widgets#50") {
		t.Fatalf("the refusal %s does not name LEGION-208's open pull request acme/widgets#50", body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got != nil {
		t.Fatalf("the refused assignment of LEGION-208 was recorded: %+v", got)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 50, Branch: "legion/LEGION-208", HeadSHA: strings.Repeat("5", 40), MergeSHA: strings.Repeat("e", 40), Failing: []string{}, Generation: 1})
	}); err != nil {
		t.Fatalf("merge LEGION-208's pull request: %v", err)
	}
	if recorder := assign(); recorder.Code != http.StatusOK {
		t.Fatalf("the assignment of LEGION-208 once its own pull request merged = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got == nil || got.Number != 42 || got.Head != sideHead {
		t.Fatalf("LEGION-208's assignment once its own pull request merged = %+v, want acme/widgets#42 at %s", got, sideHead)
	}
}

// reviewersOfTwoTasks records LEGION-209, a child of LEGION-208, standing in reviewing at
// generation 2, whose plan holds tasks a and b, a needing b so a merges, each with an implementer's
// step and a reviewer's: a's reviewer the agent reviewer, b's the agent reviewer-2. The reviewer of
// each task of running runs that task's review step. The plan rows are written first and the issue
// seeded over them (recordtest.SeedAt), at a generation the tree's seed gave no task of its own.
// Each pull request prs gives, from each task's branch, is recorded once those runs started, so the
// run of its branch names it.
func reviewersOfTwoTasks(t *testing.T, h *harness, running []string, prs func(branchOf map[string]string) []record.PullRequest) {
	t.Helper()
	const root, key, generation = "LEGION-208", "LEGION-209", 2
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Task a.", Needs: []string{"b"}, State: record.TaskWaiting},
		{Issue: key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
	}
	reviewerOf := map[string]claim.Agent{"a": "reviewer", "b": "reviewer-2"}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: reviewerOf["a"]},
		{Issue: key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: generation, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: reviewerOf["b"]},
	}
	branchOf := map[string]string{}
	records := record.NewStore()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range []string{"b", "a"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, generation, task))
			if err != nil {
				return err
			}
			branchOf[task] = branch
		}
		review := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		for _, task := range running {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, generation, task), review, record.TaskRunning); err != nil {
				return err
			}
			token, err := claim.AgentToken(testProject, key, reviewerOf[task])
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, generation, task), review,
				record.RunStart{Claim: token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: 1},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task, Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
							Agent: string(token), Generation: generation, StartedAt: &v.GivenAt}
					}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	parent := root
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Reviewing, Generation: generation, Status: "in_progress"})
	if prs == nil {
		return
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, pr := range prs(branchOf) {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the pull requests of %s: %v", key, err)
	}
}

// The own pull request the route refuses beside, and writes the assignment beside, is the
// reviewer's (record.ReviewerPullRequestRow), as its launch reads it: the pull request of the task
// its run reviews, not the issue's merge pull request, which is another task's. On LEGION-209,
// whose task a merges and whose task b the agent reviewer-2 reviews (reviewersOfTwoTasks), b's
// open pull request refuses the assignment OWN_PULL_REQUEST_OPEN, naming it, while a, the merge's
// task, has none; with b holding none, the assignment is recorded beside none though a's pull
// request is open. Where the reviewers of both tasks run their steps, the route cannot tell which
// reviewer it assigns, and refuses REVIEWER_AMBIGUOUS, naming both tasks. Each refusal records
// nothing. The control is the route reading the issue's merge pull request (MergePullRequestRow):
// the first case records the assignment, and the second refuses it.
func TestAnAssignmentIsOfTheReviewersTaskPullRequest(t *testing.T) {
	open := func(number int, branch, head string) record.PullRequest {
		return record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "acme/widgets", Number: number, Branch: branch,
			HeadSHA: head, Failing: []string{}, Generation: 2}
	}
	for _, tc := range []struct {
		name    string
		running []string
		prs     func(branchOf map[string]string) []record.PullRequest
		code    string
		names   string
	}{
		{name: "b's pull request is open, and a, the merge's task, has none", running: []string{"b"}, code: "OWN_PULL_REQUEST_OPEN", names: "acme/widgets#61",
			prs: func(branchOf map[string]string) []record.PullRequest {
				return []record.PullRequest{open(61, branchOf["b"], strings.Repeat("6", 40))}
			}},
		{name: "b holds no pull request, and a's, the merge's, is open", running: []string{"b"},
			prs: func(branchOf map[string]string) []record.PullRequest {
				return []record.PullRequest{open(60, branchOf["a"], strings.Repeat("7", 40))}
			}},
		{name: "the reviewers of both tasks run their steps", running: []string{"a", "b"}, code: "REVIEWER_AMBIGUOUS", names: "a, b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			reviewersOfTwoTasks(t, h, tc.running, tc.prs)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			got := reviewAssignmentOf(t, h, "LEGION-209")
			if tc.code == "" {
				if recorder.Code != http.StatusOK || got == nil || got.OwnPullRequest != 0 {
					t.Fatalf("the assignment = %d %s, recorded %+v; want 200 and the assignment written beside no pull request", recorder.Code, recorder.Body, got)
				}
				return
			}
			body := recorder.Body.String()
			refused(t, recorder, http.StatusConflict, tc.code)
			if !strings.Contains(body, tc.names) {
				t.Errorf("the refusal %s does not name %s", body, tc.names)
			}
			if got != nil {
				t.Fatalf("the refused assignment was recorded: %+v", *got)
			}
		})
	}
}

// recordWrite runs fn in a transaction of pool, as another writer of the record would.
func recordWrite(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, records)
	}); err != nil {
		t.Errorf("write the record: %v", err)
	}
}

// An assignment is of the generation its architect's authority was read at. A next change of
// LEGION-209 (its generation's clear, as StartNextChange runs it, and the generation raised) that
// lands while the route reads GitHub leaves no assignment for the new generation's reviewer to
// read: the route refuses it, REVIEW_ASSIGNMENT_STALE. The control, with nothing landing during
// the read, records the assignment.
func TestAnAssignmentRacingANextChangeIsRefused(t *testing.T) {
	nextChange := func(pool *store.Pool) {
		recordWrite(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue, err := records.Issue(ctx, tx, "LEGION-209")
			if err != nil {
				return err
			}
			if err := records.ClearChangeGeneration(ctx, tx, "LEGION-209", issue.Generation); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "update issues set generation = generation + 1 where key = 'LEGION-209'")
			return err
		})
	}
	for _, tc := range []struct {
		name   string
		during func(*store.Pool)
	}{{name: "control: nothing lands during the read"}, {name: "a next change lands during the read", during: nextChange}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarnessDuring(t, tc.during)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			got := reviewAssignmentOf(t, h, "LEGION-209")
			if tc.during == nil {
				if recorder.Code != http.StatusOK || got == nil {
					t.Fatalf("control: the route answered %d %s and LEGION-209's assignment is %+v; want 200 and the assignment", recorder.Code, recorder.Body, got)
				}
				return
			}
			if got != nil {
				t.Fatalf("after a next change of LEGION-209 inside the route (answered %d %s), its new generation's reviewer reads the old run's assignment %+v",
					recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
			}
			refused(t, recorder, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
		})
	}
}

// A record that lands while the route reads GitHub refuses the assignment as one standing before
// would, and nothing is recorded: LEGION-208 linking acme/widgets#42 (PULL_REQUEST_RECORDED), and
// LEGION-209 opening its own pull request (OWN_PULL_REQUEST_OPEN). The control is
// TestAnAssignmentRacingANextChangeIsRefused's, which records with nothing landing.
func TestAnAssignmentRacingARecordOfItsPullRequestIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx, records record.Store) error
		code  string
	}{
		{name: "LEGION-208 links the pull request", code: "PULL_REQUEST_RECORDED", write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 42}})
		}},
		{name: "LEGION-209 opens its own pull request", code: "OWN_PULL_REQUEST_OPEN", write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "acme/widgets",
				Number: 60, Branch: "legion/LEGION-209", HeadSHA: strings.Repeat("6", 40), Failing: []string{}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarnessDuring(t, func(pool *store.Pool) { recordWrite(t, pool, tc.write) })
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
				t.Fatalf("after %s inside the route (answered %d %s), LEGION-209 holds the assignment %+v",
					tc.name, recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
			}
			refused(t, recorder, http.StatusConflict, tc.code)
		})
	}
}

// An assignment is of the run of the tree it was written in, too. A re-admission of the tree's
// root that lands while the route reads GitHub, as admission's readmit makes it (the root's
// generation and tree run raised, then ClearTreeGeneration over the old run), leaves LEGION-209
// its own generation, so the member's generation alone binds the assignment to nothing that
// moved: the route refuses it, REVIEW_ASSIGNMENT_STALE, and the new run reads none. The control
// is TestAnAssignmentRacingANextChangeIsRefused's, which records with nothing landing.
func TestAnAssignmentRacingATreeReadmissionIsRefused(t *testing.T) {
	readmit := func(pool *store.Pool) {
		recordWrite(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			root, err := records.Issue(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update issues set generation = generation + 1, tree_generation = generation + 1 where key = 'LEGION-208'"); err != nil {
				return err
			}
			_, err = records.ClearTreeGeneration(ctx, tx, "LEGION-208", root.Generation,
				func(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error { return nil })
			return err
		})
	}
	h := newReviewAssignHarnessDuring(t, readmit)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
		t.Fatalf("after a re-admission of LEGION-208 inside the route (answered %d %s), its new run's reviewer of LEGION-209 reads the old run's assignment %+v",
			recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
	}
	refused(t, recorder, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
}

// movedHeadRefusal is the refusal of the launch of a reviewer whose assigned pull request GitHub
// answers at another head, past the bound of the wait for a new assignment, worded as the daemon's
// readReviewBase words it: it ends with the clause the route reads (reviewround.MovedHeadFix),
// which the daemon's TestAnAssignedReviewerWhosePullRequestMovedFailsAtTheKeepsBound holds its own
// failure to carry. otherRefusal is a launch the runtime refused for any other cause.
var (
	movedHeadRefusal = fmt.Errorf("GitHub answers acme/widgets#42 at head %q, not at %s, the head its architect assigned this reviewer, "+
		"and no new assignment came within 3h5m0s of the launch, so the reviewer does not launch: %s", movedOnHead, sideHead, reviewround.MovedHeadFix)
	otherRefusal = errors.New("the runtime refused the launch")
)

// failedReviewer is the reviewer of issue, of tree, failed on the refusal of a reviewer whose
// assigned pull request moved (movedHeadRefusal), the one failure the route retries.
func failedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	return failedReviewerOn(t, h, tree, issue, movedHeadRefusal)
}

// failedReviewerOn is the reviewer of issue, of tree, failed on its launch budget: the runtime
// refused each of the harness's three launches with refusal, so the claim's window of failed
// launches is full and its failure ends with refusal's text.
func failedReviewerOn(t *testing.T, h *harness, tree, issue string, refusal error) (*supervise.Machine, claim.Token) {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", tree, err)
	}
	refusedLaunch := fake.SpawnResult{Err: refusal}
	h.runtime.ScriptSpawn(refusedLaunch, refusedLaunch, refusedLaunch)
	m, _, err := h.supervisor.Create(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: tree, Issue: issue,
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	_ = m.Handle(h.ctx, supervise.RequestSpawn{Claim: token})
	if c := m.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 3 || !strings.HasSuffix(c.Failure, refusal.Error()) {
		t.Fatalf("setup: the reviewer is %s counting the failed launches %v, failed %q; want failed with the harness's limit of three on %q",
			c.State, c.LaunchFailureTimes, c.Failure, refusal)
	}
	return m, token
}

// crashedReviewer is the reviewer of issue, of tree, failed as a crash-looping one fails: its
// process came up, died, and the runtime refused each relaunch, so the claim failed on the death
// (supervise.CauseDied), whose relaunches spent the launch budget.
func crashedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	token, _ := h.launchIn(tree, issue, claim.RoleReviewer)
	h.ready(token, "ses_reviewer", 1)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the relaunch")}
	h.runtime.ScriptSpawn(refused, refused, refused)
	h.runtime.ScriptResume(refused, refused, refused)
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	_ = m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Gone}})
	if c := m.Claim(); c.State != supervise.StateFailed || c.FailureCause != supervise.CauseDied {
		t.Fatalf("setup: the reviewer whose process died is %s, failed %q for %q; want failed for %q", c.State, c.Failure, c.FailureCause, supervise.CauseDied)
	}
	return m, token
}

// launchesOf counts every start the harness's runtime was asked for, fresh or resumed.
func launchesOf(h *harness) int {
	return len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume"))
}

// The architect's assignment is its fix for a reviewer that failed on an assigned pull request's
// moved head, so the route that records it retries a reviewer of the issue that failed on that
// refusal: the claim's window of failed launches is emptied and the workflow's retry launches it at
// once, with no controller's step. An assignment the route refuses retries nothing.
func TestAnAssignmentRetriesTheIssuesFailedReviewer(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		retries    bool
	}{
		{name: "an assignment the route records", head: sideHead, retries: true},
		{name: "control: an assignment the route refuses, HEAD_NOT_CURRENT", head: movedOnHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
			spawns := len(h.runtime.CallsOf("Spawn"))
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": tc.head}, nil)
			got := m.Claim()
			if !tc.retries {
				refused(t, recorder, http.StatusConflict, "HEAD_NOT_CURRENT")
				if got.State != supervise.StateFailed || len(h.runtime.CallsOf("Spawn")) != spawns {
					t.Fatalf("a refused assignment left %s %s after %d launches, want it failed, launched no more", token, got.State, len(h.runtime.CallsOf("Spawn"))-spawns)
				}
				return
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("the assignment = %d %s, want 200", recorder.Code, recorder.Body)
			}
			if got.State == supervise.StateFailed || got.Locator == nil || len(got.LaunchFailureTimes) != 0 || len(h.runtime.CallsOf("Spawn")) != spawns+1 {
				t.Fatalf("after the assignment %s is %s over %+v counting the failed launches %v, launched %d more times; want it launched once at once, counting none",
					token, got.State, got.Locator, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns)
			}
		})
	}
}

// The route retries a failed reviewer only where it failed on the refusal the assignment fixes
// (reviewround.FailedOnMovedHead). A reviewer that failed for any other cause — a crash loop, whose
// process died until the relaunches ran out, or a launch the runtime refused — is left as it
// stands however often its architect assigns it: its window of failed launches is not emptied,
// nothing is launched, and the claim stays failed on the failure it had, for the retries every
// failed worker has. Each assignment is still recorded. The control is the route that retried a
// reviewer failed for any cause: it relaunches both.
func TestAnAssignmentLeavesAReviewerThatFailedForAnotherCause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed func(t *testing.T, h *harness) *supervise.Machine
	}{
		{name: "a crash-looping reviewer", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := crashedReviewer(t, h, "LEGION-208", "LEGION-209")
			return m
		}},
		{name: "a reviewer whose launches the runtime refused", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := failedReviewerOn(t, h, "LEGION-208", "LEGION-209", otherRefusal)
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			m := tc.failed(t, h)
			before, launches := m.Claim(), launchesOf(h)
			if reviewround.FailedOnMovedHead(before.Failure) {
				t.Fatalf("setup: the reviewer's failure %q is the moved head's", before.Failure)
			}
			for _, assigned := range []struct {
				number int
				head   string
			}{{42, sideHead}, {43, nextSideHead}, {42, sideHead}} {
				recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
					"repo": "acme/widgets", "pullRequest": assigned.number, "head": assigned.head}, nil)
				if recorder.Code != http.StatusOK {
					t.Fatalf("the assignment of #%d = %d %s, want 200", assigned.number, recorder.Code, recorder.Body)
				}
				if got := reviewAssignmentOf(t, h, "LEGION-209"); got == nil || got.Number != assigned.number || got.Head != assigned.head {
					t.Fatalf("after the assignment of #%d at %s the record holds %+v", assigned.number, assigned.head, got)
				}
				got := m.Claim()
				if got.State != supervise.StateFailed || got.Failure != before.Failure || got.FailureCause != before.FailureCause ||
					!reflect.DeepEqual(got.LaunchFailureTimes, before.LaunchFailureTimes) || launchesOf(h) != launches {
					t.Fatalf("after the assignment of #%d the reviewer is %s, failed %q for %q, counting the failed launches %v, launched %d more times; "+
						"want it left failed %q for %q, counting %v, launched no more",
						assigned.number, got.State, got.Failure, got.FailureCause, got.LaunchFailureTimes, launchesOf(h)-launches,
						before.Failure, before.FailureCause, before.LaunchFailureTimes)
				}
			}
		})
	}
}

// A reviewer an operator stopped is retired, and stays so: the route retries a failed reviewer and
// no other, even one that failed on the moved head before the operator stopped it and so still
// carries that failure (supervise.Claim.FailureCause's doc). The assignment is recorded and nothing
// is launched. The control is the route whose guard took a retired claim too
// (supervise.FailedOrRetired), as the machine's retry row does: it relaunches the stopped reviewer.
func TestAnAssignmentLeavesAReviewerTheOperatorStopped(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
	}
	before, launches := m.Claim(), launchesOf(h)
	if before.State != supervise.StateRetired || !reviewround.FailedOnMovedHead(before.Failure) {
		t.Fatalf("setup: the stopped reviewer is %s, failed %q; want retired, still carrying the moved head's failure", before.State, before.Failure)
	}
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, recorded %+v; want 200 and recorded", recorder.Code, recorder.Body, reviewAssignmentOf(t, h, "LEGION-209"))
	}
	if got := m.Claim(); got.State != supervise.StateRetired || launchesOf(h) != launches {
		t.Fatalf("after the assignment the stopped reviewer is %s, launched %d more times; want it retired, launched no more", got.State, launchesOf(h)-launches)
	}
}

// The route's retry is a start a route asks for, so it answers once the start is under way, as
// every such route does (startUnderWay, dispatch://INFRA-5649 R4): a start that hangs on its pod
// holds no architect. The route answers 200 within the bound while the reviewer's start still
// hangs, the reviewer was written launching, and once the start is let go the reviewer is
// launched, once. The control is the route that waited for the whole start (Machine.Handle): it
// answers nothing until the start is let go.
func TestAnAssignmentAnswersWhileTheReviewersStartRuns(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	spawns := len(h.runtime.CallsOf("Spawn"))
	hung := hangStarts(t, h, nil)

	recorder := answerWithinTime(t, "the assignment that retries the failed reviewer", 5*time.Second, func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	})
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, want 200 and recorded", recorder.Code, recorder.Body)
	}
	if state := m.View().Claim.State; state != supervise.StateLaunching {
		t.Fatalf("while its start hangs the reviewer reads %s, want launching", state)
	}

	hung.release()
	got := startEnded(h, token)
	if got.State == supervise.StateFailed || got.Locator == nil || len(got.LaunchFailureTimes) != 0 || len(h.runtime.CallsOf("Spawn")) != spawns+1 {
		t.Fatalf("once its start was let go the reviewer is %s over %+v counting the failed launches %v, launched %d more times; want it launched once, counting none",
			got.State, got.Locator, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns)
	}
}

// A daemon that is stopping begins no start (startUnderWay's stopRefusal), and the route's retry
// is one: the assignment is recorded and answered 200 as before, the reviewer stays failed, nothing
// is launched, and the server logs the refusal. The control is the route that posted the retry past
// that check: it launches the reviewer while the daemon stops.
func TestAStoppingDaemonRefusesTheAssignmentsRetry(t *testing.T) {
	stopping, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	h := newReviewAssignHarnessStopping(t, stopping)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, _ := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	launches := launchesOf(h)
	stop()

	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment while the daemon stops = %d %s, want 200 and recorded", recorder.Code, recorder.Body)
	}
	if got := m.Claim(); got.State != supervise.StateFailed || launchesOf(h) != launches {
		t.Fatalf("while the daemon stops the assignment left the reviewer %s, launched %d more times; want it failed, launched no more",
			got.State, launchesOf(h)-launches)
	}
	if logged := h.serverLog.String(); !strings.Contains(logged, "the daemon is stopping") {
		t.Errorf("the server logged no refusal of the retry for the daemon's stop:\n%s", logged)
	}
}
