package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHostReviewerUsesCompiledGitBehindTheWorkspaceWrapper(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
	const git = "/usr/bin/git"
	version, err := exec.CommandContext(t.Context(), git, "--version").Output()
	if err != nil {
		t.Skipf("the system Git executable is unavailable: %v", err)
	}
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "git")
	if err := testexec.WriteFile(wrapper, []byte("#!/bin/sh\nprintf 'workspace wrapper\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+filepath.Dir(git))
	p := plan{
		tools: map[string]string{"git": wrapper},
		prepareReview: func(context.Context, string, ghrepo.Repository, ghrepo.Repository, string, string, string) error {
			return nil
		},
	}
	s := launchSpecs(config.Config{}, &p, quietLogger(), true, nil, nil, nil)
	s.stateDir = t.TempDir()
	env, err := s.reviewerEnvironment(t.Context(), supervise.Claim{}, runtime.SpawnSpec{
		ReviewHead: "0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.CommandContext(t.Context(), env[workspace.ReviewGitExecEnv], "--version").Output()
	if err != nil || string(got) != string(version) {
		t.Fatalf("reviewer Git %q answered %q, %v, want %q", env[workspace.ReviewGitExecEnv], got, err, version)
	}
}

func TestHostReviewerPreparesObjectsInTheExistingWorkspace(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	var ensured, headsRead []string
	var refuse, refuseHead error
	repo, reviewed := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme/deploy")
	bot := runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}
	state := t.TempDir()
	s := specs{
		stateDir: state, project: "s1", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "release/v7.1"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return bot, nil
		},
		hostWorkspaces: true,
		ensureWorkspace: func(_ context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
			ensured = append(ensured, "workspace "+issue+" "+repo.String()+"@"+defaultBranch)
			return nil
		},
		reviewCommits: func(_ context.Context, issue string, _ claim.Token) (ghrepo.Repository, string, string, error) {
			headsRead = append(headsRead, issue)
			return reviewed, head, base, refuseHead
		},
		prepareReview: func(_ context.Context, issue string, repo, from ghrepo.Repository, _, base, at string) error {
			ensured = append(ensured, "review objects "+issue+" "+repo.String()+" from "+from.String()+" "+base+".."+at)
			return refuse
		},
		reviewGit: "/usr/bin/git",
	}
	launch := func(role claim.Role) (runtime.SpawnSpec, error) {
		t.Helper()
		token, err := claim.NewToken("s1", "S1-2", role)
		if err != nil {
			t.Fatal(err)
		}
		return s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: role})
	}

	spec, err := launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec of the reviewer: %v", err)
	}
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review objects S1-2 acme/widgets from acme/deploy " + base + ".." + head}; !slices.Equal(ensured, want) {
		t.Errorf("the reviewer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != head || !slices.Equal(headsRead, []string{"S1-2"}) {
		t.Errorf("the reviewer's spec names head %q after reading the heads of %q, want %s read once for S1-2", spec.ReviewHead, headsRead, head)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("the reviewer is told %s instead of using the runtime's normal Git environment", name)
		}
	}
	if got := spec.Env[workspace.ReviewGitExecEnv]; got != "/usr/bin/git" {
		t.Errorf("the reviewer's %s = %q, want the git that prepared its objects", workspace.ReviewGitExecEnv, got)
	}
	want := bot.Env()
	want[workspace.ReviewHeadEnv], want[workspace.ReviewBaseEnv] = head, base
	for name, value := range want {
		if spec.Env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, spec.Env[name], value)
		}
	}

	ensured, headsRead = nil, nil
	spec, err = launch(claim.RoleImplementer)
	if err != nil {
		t.Fatalf("SpawnSpec of the implementer: %v", err)
	}
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1"}; !slices.Equal(ensured, want) {
		t.Errorf("the implementer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != "" || len(headsRead) != 0 {
		t.Errorf("the implementer's spec names head %q after reading the heads of %q, want none read", spec.ReviewHead, headsRead)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("the implementer is told %s instead of using the runtime's normal Git environment", name)
		}
	}

	refuse = errors.New("the recorded commit is unavailable")
	reviewer, err := claim.NewToken("s1", "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launch(claim.RoleReviewer); !errors.Is(err, refuse) || !strings.Contains(err.Error(), string(reviewer)) {
		t.Errorf("SpawnSpec with an unavailable commit = %v, want the refusal naming the claim", err)
	}
	refuse, refuseHead = nil, errors.New("the store did not answer")
	if _, err := launch(claim.RoleReviewer); err == nil || !strings.Contains(err.Error(), string(reviewer)) || !strings.Contains(err.Error(), "the store did not answer") {
		t.Errorf("SpawnSpec with a head read that failed = %v, want the refusal naming the claim", err)
	}

	ensured, headsRead, refuseHead = nil, nil, nil
	s.hostWorkspaces = false
	spec, err = launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec under a runtime that provisions its own: %v", err)
	}
	if len(ensured) != 0 {
		t.Errorf("a pod reviewer's launch ensured %q on the host, want nothing", ensured)
	}
	if spec.ReviewHead != head || spec.ReviewBase != base || spec.ReviewRepository != reviewed {
		t.Errorf("pod review commits = %s..%s of %s, want %s..%s of %s", spec.ReviewBase, spec.ReviewHead, spec.ReviewRepository, base, head, reviewed)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("a pod reviewer's spec carries %s, which the Sandbox runtime sets itself", name)
		}
	}
}

// Delivery can read an empty head before an issue has a pull request.
// A repository reviewer cannot launch without that record.
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", captureReviewClaim); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	if _, head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", captureReviewClaim); err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
		t.Fatalf("review launch without a pull request = %q..%q, %v; want a refusal that is no wait", base, head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", captureReviewClaim); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}

func TestAReviewersLaunchReadsTheHeadOfItsOwnTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "b",
		openOn(42, "legion/CAPTURE-1", "head-a"),
		openOn(43, "legion/CAPTURE-1.b", "head-b"))
	w := readRuntime(pool, "", quietLogger())
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.SetStepWait(ctx, tx, "CAPTURE-1", 1, "b", record.StepWaitNone, nil)
	}); err != nil {
		t.Fatal(err)
	}
	const token claim.Token = "legion-capture-capture-1-reviewer-2"
	if head, err := w.reviewHead(ctx, "CAPTURE-1", token); err != nil || head != "head-b" {
		t.Fatalf("%s reviews %q, %v; want head-b", token, head, err)
	}
}

// A reviewer agent that runs no reviewer step reviews the pull request of its latest stored run,
// not the issue's merge pull request, which is another task's. CAPTURE-1's task b is reviewed by
// reviewer-2, and its task a needs b, so a merges; b's review passed and b is done, and a runs its
// implementer's step. An ended run keeps whatever pull request it held while open: one ended with
// no pull request reviews no head before b's #43 is recorded and still reviews none after #43 is
// recorded later, though a's #42 is the merge's (neither late-binding an ended run nor falling
// back to branch ranking or a's head-a). A distinct ended reviewer run of b that was open when #43
// was recorded stored #43 while open, so the idle reviewer reviews b's head-b and not a's head-a:
// the head a held message or a resume relaunches it at (supervise's reviewHeadHolds,
// specs.workerSpawnSpec).
//
// The fault it catches is the reviewer of one task relaunched at the merging task's head, or an
// ended run late-bound to a pull request recorded after it ended.
// The control is workflow's Engine.ReviewedPullRequest taking its MergePullRequestRow fallback
// when RunOfClaim found an ended run (gate its run branch on run.Mark == record.RunOpen):
// reviewer-2 then reads a's head-a in both cases instead of none and head-b.
func TestAReviewerThatRunsNoStepReviewsTheTaskOfTheStepItRanLast(t *testing.T) {
	t.Parallel()
	const token claim.Token = "legion-capture-capture-1-reviewer-2"
	seed := func(t *testing.T, recordWhileOpen bool) (*store.Pool, *workflowRuntime, map[string]string) {
		t.Helper()
		ctx := t.Context()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		branchOf := map[string]string{}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutStanding(ctx, tx, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
				Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"},
				record.PhaseCopy{Phase: phase.Implementing}); err != nil {
				return err
			}
			v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
				GivenAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
			tasks := []record.PlanTask{
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", Needs: []string{"b"}, State: record.TaskWaiting},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
			}
			if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			for _, task := range []string{"b", "a"} {
				branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, task))
				if err != nil {
					return err
				}
				branchOf[task] = branch
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"),
				record.TaskPlace{Kind: record.PlaceStep, Position: 2},
				record.RunStart{Claim: token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: 1},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: "b", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
							Agent: string(token), Generation: 1, StartedAt: &v.GivenAt}
					}})
			if err != nil {
				return err
			}
			if recordWhileOpen {
				if err := records.PutPullRequest(ctx, tx, openOn(43, branchOf["b"], "head-b")); err != nil {
					return err
				}
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, openOn(42, branchOf["a"], "head-a"))
		}); err != nil {
			t.Fatalf("seed CAPTURE-1's tasks a and b: %v", err)
		}
		return pool, readRuntime(pool, "", quietLogger()), branchOf
	}

	t.Run("ended without a pull request", func(t *testing.T) {
		ctx := t.Context()
		pool, w, branchOf := seed(t, false)
		if head, err := w.reviewHead(ctx, "CAPTURE-1", token); err != nil || head != "" {
			t.Fatalf("%s, which runs no step and ran b's review, reviews %q, %v while b has no pull request; want none, not the merge's head-a", token, head, err)
		}
		records := record.NewStore()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPullRequest(ctx, tx, openOn(43, branchOf["b"], "head-b"))
		}); err != nil {
			t.Fatalf("record b's pull request #43: %v", err)
		}
		if head, err := w.reviewHead(ctx, "CAPTURE-1", token); err != nil || head != "" {
			t.Fatalf("%s, whose ended review run of b named no pull request, reviews %q, %v after #43 is recorded later; want none, not late-bound head-b or the merge's head-a", token, head, err)
		}
	})

	t.Run("open when its pull request was recorded", func(t *testing.T) {
		ctx := t.Context()
		_, w, _ := seed(t, true)
		if head, err := w.reviewHead(ctx, "CAPTURE-1", token); err != nil || head != "head-b" {
			t.Fatalf("%s, which runs no step and ran b's review while #43 was recorded, reviews %q, %v; want b's head-b, not the merge's head-a", token, head, err)
		}
	})
}

// A reviewer's launch reads its commits from the pull request its task's round judges, which an
// issue may open on any branch and link, not only from a pull request on the task's own branch.
// CAPTURE-1 links acme/widgets#9118, open on legion/LINUX-3694, another issue's branch, and has no
// pull request on legion/CAPTURE-1, so the run of its one task's review names none. That task
// works the issue's links (workflow's worksLinks), so its reviewer launches at #9118's head over
// the base tip GitHub answers for #9118, both while its review runs and before that run starts,
// and a send to it is fenced to that head. A launch stays refused where the #9118 the issue links
// is closed, and for the reviewer of task b of a plan whose task a needs b: b does not merge, and
// its round judges its own pull request alone.
//
// The fault it catches is a launch that reads only the pull request on its task's branch, refused
// as having no pull request while the issue's open pull request is linked on another branch.
func TestAReviewersLaunchReadsThePullRequestItsIssueLinksOnAnotherBranch(t *testing.T) {
	t.Parallel()
	const (
		linkedHead = "9118000000000000000000000000000000009118"
		linkedBase = "ba5e000000000000000000000000000000009118"
		reviewerB  = claim.Token("legion-capture-capture-1-reviewer-2")
	)
	issueAt := func(at phase.Phase) record.Issue {
		return record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: at, Generation: 1, Status: "in_progress", Rank: "U"}
	}
	seededAt := func(at phase.Phase) func(*testing.T, *store.Pool) {
		return func(t *testing.T, pool *store.Pool) {
			t.Helper()
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, record.NewStore(), issueAt(at), at)
				return err
			}); err != nil {
				t.Fatalf("seed CAPTURE-1 at %s: %v", at, err)
			}
		}
	}
	bNeededByA := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.PutStanding(ctx, tx, issueAt(phase.Reviewing), record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
				return err
			}
			v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
				GivenAt: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
			tasks := []record.PlanTask{
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", Needs: []string{"b"}, State: record.TaskWaiting},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Issue: "CAPTURE-1", Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
			}
			if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			for _, task := range []string{"b", "a"} {
				if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, task)); err != nil {
					return err
				}
			}
			b, review := storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}
			if err := records.MoveTask(ctx, tx, b, review, record.TaskRunning); err != nil {
				return err
			}
			_, err := records.StartRun(ctx, tx, b, review, record.RunStart{Claim: reviewerB, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: 1},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "b", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Agent: string(reviewerB),
						Generation: 1, StartedAt: &v.GivenAt}
				}})
			return err
		}); err != nil {
			t.Fatalf("seed CAPTURE-1's task a, which needs b, with b at its review: %v", err)
		}
	}
	open := linkedPullRow("CAPTURE-1", "acme/widgets", 9118, "legion/LINUX-3694", linkedHead)
	closed := open
	closed.State = record.PullRequestClosed
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *store.Pool)
		linked record.PullRequest
		token  claim.Token
		reads  bool
	}{
		{name: "the reviewer of the issue's one task", seed: seededAt(phase.Reviewing), linked: open, token: captureReviewClaim, reads: true},
		{name: "the reviewer before its first run", seed: seededAt(phase.Implementing), linked: open, token: captureReviewClaim, reads: true},
		{name: "a linked pull request that closed", seed: seededAt(phase.Reviewing), linked: closed, token: captureReviewClaim},
		{name: "the reviewer of a task that does not merge", seed: bNeededByA, linked: open, token: reviewerB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/9118" {
					githubtest.Unexpected(t, w, r)
					return
				}
				fmt.Fprintf(w, `{"number":9118,"head":{"sha":%q},"base":{"sha":%q}}`, linkedHead, linkedBase)
			}})
			pool := isolatedOutboxPool(t)
			tc.seed(t, pool)
			seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 9118}}, tc.linked)
			w := readRuntime(pool, github, quietLogger())
			reviewed, head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", tc.token)
			fenced, fenceErr := w.reviewHead(t.Context(), "CAPTURE-1", tc.token)
			if !tc.reads {
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" || fenceErr != nil || fenced != "" {
					t.Fatalf("%s's launch reads %q..%q, %v, fenced to %q, %v; want a refusal that is no wait, and no head", tc.token, base, head, err, fenced, fenceErr)
				}
				return
			}
			if err != nil || head != linkedHead || base != linkedBase || reviewed != acmeWidgets {
				t.Fatalf("%s's launch reads %q..%q of %s, %v; want linked #9118's %s..%s of %s", tc.token, base, head, reviewed, err, linkedBase, linkedHead, acmeWidgets)
			}
			if fenceErr != nil || fenced != linkedHead {
				t.Fatalf("a send to %s is fenced to %q, %v; want the head its launch read, %s", tc.token, fenced, fenceErr, linkedHead)
			}
		})
	}
}

// fetchOriginActs is workspace acts whose review preparation records where its fetch goes and the
// token it presents, and fetches nothing. Every other act is the embedded nil interface's, so a
// test that reaches one fails.
type fetchOriginActs struct {
	workspaceActs
	mu      sync.Mutex
	fetches []string
}

func (a *fetchOriginActs) PrepareReview(ctx context.Context, _ string, _ reviewObjects, origin reviewOrigin, _ paneuser.Lines) error {
	token, err := origin.Token(ctx)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fetches = append(a.fetches, origin.URL+" as "+token)
	return nil
}

func (*fetchOriginActs) CloneLockAcross(string) sync.Locker { return nil }

// A tmux reviewer's launch prepares the commits it reviews from the repository of the pull request
// it reviews, which can be another than the issue's. CAPTURE-1, of acme/widgets, links
// partner/deploy#6990, open on fix/deploy, and has no pull request of its own, so the launch reads
// #6990's head and base. Its preparation (outbox.ensureReviewObjects) fetches them into CAPTURE-1's
// shared clone from partner/deploy on GitHub, with the implement App's read token for partner.
//
// The fault it catches is a preparation that fetches from the issue's own repository, which holds
// neither commit of another repository's pull request, so the launch fails there.
func TestAReviewersLaunchFetchesFromTheRepositoryOfThePullRequestItReviews(t *testing.T) {
	t.Parallel()
	const head, base = "6990000000000000000000000000000000006990", "ba5e000000000000000000000000000000006990"
	deploy := ghrepo.MustParse("partner/deploy")
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/partner/deploy/pulls/6990" {
			githubtest.Unexpected(t, w, r)
			return
		}
		fmt.Fprintf(w, `{"number":6990,"head":{"sha":%q},"base":{"sha":%q}}`, head, base)
	}})
	pool := isolatedOutboxPool(t)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, record.NewStore(), record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1,
			Status: "in_progress", Rank: "U"}, phase.Reviewing)
		return err
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 at reviewing: %v", err)
	}
	seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: deploy.String(), Number: 6990}},
		linkedPullRow("CAPTURE-1", deploy.String(), 6990, "fix/deploy", head))
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	acts := &fetchOriginActs{}
	r := &outbox{stateDir: t.TempDir(), tokens: roleTokens{}, log: quietLogger(),
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime()}}, acts: acts}
	w := readRuntime(pool, github, quietLogger())
	s := specs{
		stateDir: t.TempDir(), project: "capture", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: acmeWidgets, DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		reviewCommits:   w.reviewCommits,
		prepareReview:   r.ensureReviewObjects,
		reviewGit:       "/usr/bin/git",
	}
	spec, err := s.SpawnSpec(t.Context(), supervise.Claim{Token: captureReviewClaim, Issue: "CAPTURE-1", Tree: "CAPTURE-1", Role: claim.RoleReviewer})
	if err != nil || spec.ReviewHead != head || spec.ReviewBase != base {
		t.Fatalf("the reviewer's launch = %q..%q, %v; want #6990's %s..%s", spec.ReviewBase, spec.ReviewHead, err, base, head)
	}
	want := workspace.GitHubURL(deploy) + " as " + string(appauth.Implement) + "-app-token-for-partner-read"
	if !slices.Equal(acts.fetches, []string{want}) {
		t.Fatalf("the reviewer's launch prepared its commits fetching %q, want once from %s", acts.fetches, want)
	}
}

// The base comes from the same answer as the head, and only where that answer names the recorded
// head. An answer at another head, and GitHub's trouble, are waits the launch is tried again for,
// charged nothing (supervise.ErrLaunchWaits); an answer with no full base, a refusal GitHub would
// give again and a record whose head is no full commit ID are refusals.
func TestReviewerUsesTheBaseFromTheMatchingPullRequest(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name, recorded, remoteHead, remoteBase, want string
		status                                       int
		waits                                        bool
	}{
		{name: "matched", recorded: head, remoteHead: head, remoteBase: base, want: base},
		{name: "moved", recorded: head, remoteHead: base, remoteBase: head, waits: true},
		{name: "GitHub's outage", recorded: head, status: http.StatusBadGateway, waits: true},
		{name: "missing base", recorded: head, remoteHead: head},
		{name: "GitHub's refusal", recorded: head, status: http.StatusNotFound},
		{name: "a recorded head that is no commit ID", recorded: "code", remoteHead: "code", remoteBase: base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/42" {
					http.NotFound(w, r)
					return
				}
				if tc.status != 0 {
					http.Error(w, `{"message":"no"}`, tc.status)
					return
				}
				fmt.Fprintf(w, `{"number":42,"head":{"sha":%q},"base":{"sha":%q}}`, tc.remoteHead, tc.remoteBase)
			}))
			t.Cleanup(github.Close)
			w := readRuntime(nil, github.URL, quietLogger())
			pr := record.PullRequest{Issue: "LEGION-1", Repo: "acme/widgets", Number: 42, HeadSHA: tc.recorded}
			got, err := w.readReviewBase(t.Context(), pr)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("review base = %q, %v; want %q, refusal=%v", got, err, tc.want, tc.want == "")
			}
			if waits := errors.Is(err, supervise.ErrLaunchWaits); waits != tc.waits {
				t.Fatalf("review base read %v waits = %t, want %t", err, waits, tc.waits)
			}
		})
	}
}
