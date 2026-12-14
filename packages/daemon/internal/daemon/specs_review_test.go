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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
		prepareReview: func(context.Context, string, ghrepo.Repository, string, string, string) error {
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
	repo := ghrepo.MustParse("acme/widgets")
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
		reviewCommits: func(_ context.Context, issue string, _ claim.Token, _ time.Time) (string, string, error) {
			headsRead = append(headsRead, issue)
			return head, base, refuseHead
		},
		prepareReview: func(_ context.Context, issue string, repo ghrepo.Repository, _, base, at string) error {
			ensured = append(ensured, "review objects "+issue+" "+repo.String()+" "+base+".."+at)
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
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review objects S1-2 acme/widgets " + base + ".." + head}; !slices.Equal(ensured, want) {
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
	if spec.ReviewHead != head || spec.ReviewBase != base {
		t.Errorf("pod review commits = %s..%s, want %s..%s", spec.ReviewBase, spec.ReviewHead, base, head)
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
	if head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", captureReviewClaim, time.Time{}); err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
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
// The control is record.ReviewerPullRequestRow taking its MergePullRequestRow fallback when
// RunOfClaim found an ended run (gate its run branch on run.Mark == record.RunOpen):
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

// The base comes from the same answer as the head, and only where that answer names the recorded
// head. GitHub's trouble is a wait the launch is tried again for, charged nothing
// (supervise.ErrLaunchWaits), and so is an answer at another head for the issue's own pull request.
// For an assignment, which only the architect's next assignment updates, an answer at another head
// is a wait while the launch is younger than firstMessageKeepBound from its raise, and a refusal
// past it or where the launch records no raise. An answer with no full base, a refusal GitHub would
// give again and a record whose head is no full commit ID are refusals.
func TestReviewerUsesTheBaseFromTheMatchingPullRequest(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	now := time.Now()
	for _, tc := range []struct {
		name, recorded, remoteHead, remoteBase, want string
		status                                       int
		assigned, waits                              bool
		raised                                       time.Time
	}{
		{name: "matched", recorded: head, remoteHead: head, remoteBase: base, want: base},
		{name: "matched, of an assignment", recorded: head, remoteHead: head, remoteBase: base, assigned: true, want: base},
		{name: "moved", recorded: head, remoteHead: base, remoteBase: head, waits: true},
		{name: "moved, of an assignment, a launch raised now", recorded: head, remoteHead: base, remoteBase: head, assigned: true, raised: now, waits: true},
		{name: "moved, of an assignment, a launch raised a minute inside the bound", recorded: head, remoteHead: base, remoteBase: head, assigned: true,
			raised: now.Add(-firstMessageKeepBound + time.Minute), waits: true},
		{name: "moved, of an assignment, a launch raised past the bound", recorded: head, remoteHead: base, remoteBase: head, assigned: true,
			raised: now.Add(-firstMessageKeepBound - time.Minute)},
		{name: "moved, of an assignment, a launch that records no raise", recorded: head, remoteHead: base, remoteBase: head, assigned: true},
		{name: "GitHub's outage", recorded: head, status: http.StatusBadGateway, waits: true},
		{name: "GitHub's outage, of an assignment", recorded: head, status: http.StatusBadGateway, assigned: true, waits: true},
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
			got, err := w.readReviewBase(t.Context(), pr, tc.assigned, tc.raised)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("review base = %q, %v; want %q, refusal=%v", got, err, tc.want, tc.want == "")
			}
			if waits := errors.Is(err, supervise.ErrLaunchWaits); waits != tc.waits {
				t.Fatalf("review base read %v waits = %t, want %t", err, waits, tc.waits)
			}
		})
	}
}

// The heads of the assigned-review cases: the head the architect assigns, the head GitHub answers
// once that pull request moved on, the head of the issue's own pull request, and the base tips
// GitHub answers for each.
const (
	assignedHead      = "a5519e0d0000000000000000000000000000a5ed"
	assignedMovedHead = "a5519e0d0000000000000000000000000000b0ed"
	ownHead           = "0b0e000000000000000000000000000000000001"
	assignedBase      = "ba5e000000000000000000000000000000000042"
	ownPullRequest    = 86
	ownBase           = "ba5e000000000000000000000000000000000086"
)

// assignedReviewGitHub answers acme/widgets' pull request 42 at head, on assignedBase, and the
// issue's own pull request 86 at ownHead, on ownBase; every other request is a 404.
func assignedReviewGitHub(t *testing.T, head string) string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/42":
			fmt.Fprintf(w, `{"number":42,"head":{"sha":%q},"base":{"sha":%q}}`, head, assignedBase)
		case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", ownPullRequest):
			fmt.Fprintf(w, `{"number":%d,"head":{"sha":%q},"base":{"sha":%q}}`, ownPullRequest, ownHead, ownBase)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// recordWrite is one write of a test's record, run with the record store.
type recordWrite func(ctx context.Context, tx pgx.Tx, records record.Store) error

// seedAssignedReview records CAPTURE-1 and CAPTURE-2 on acme/widgets at generation 1, then runs
// each of writes, all in one transaction.
func seedAssignedReview(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	issues := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
			if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: key, Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
				return err
			}
		}
		return nil
	}
	writeRecords(t, pool, append([]recordWrite{issues}, writes...)...)
}

// writeRecords runs each of writes in one transaction.
func writeRecords(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, write := range writes {
			if err := write(ctx, tx, records); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the record: %v", err)
	}
}

// assignReview is the write of an assignment of acme/widgets' pull request number at head to the
// reviewer of issue, written while issue had no own pull request.
func assignReview(issue string, number int, head string) recordWrite {
	return assignReviewBeside(issue, number, head, 0)
}

// assignReviewBeside is assignReview written beside issue's own pull request own (0 for none), as
// the route writes it (record.ReviewAssignment.OwnPullRequest).
func assignReviewBeside(issue string, number int, head string, own int) recordWrite {
	return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1, OwnPullRequest: own,
			Repo: "acme/widgets", Number: number, Head: head, AssignedBy: "legion-CAPTURE-1-architect", AssignedAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)})
	}
}

// A reviewer launches on the commits of the issue's own open pull request, else on the pull request
// and head its tree's architect assigned it, else on the issue's own merged or closed pull request:
// its head, read with no call to GitHub, fences delivery, and its launch reads the base from
// GitHub's answer for that pull request at that head. With none, the launch is refused as before.
// An assignment of another issue assigns nothing here. A head GitHub no longer answers is never the
// head GitHub names: for the issue's own pull request it is a wait, since intake records the push;
// for an assignment, which nothing updates, it is a refusal the launch budget charges, naming the
// head GitHub answers and telling the architect to assign it again. A next change's clear takes
// the assignment away.
func TestAnAssignedReviewLaunchesAtTheAssignedHead(t *testing.T) {
	t.Parallel()
	own := func(state record.PullRequestState) recordWrite {
		return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			pr := record.PullRequest{State: state, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: ownPullRequest,
				Branch: "legion/CAPTURE-1", HeadSHA: ownHead, Failing: []string{}, Generation: 1}
			if state == record.PullRequestMerged {
				pr.MergeSHA = strings.Repeat("e", 40)
			}
			return records.PutPullRequest(ctx, tx, pr)
		}
	}
	ownOpen, ownMerged, ownClosed := own(record.PullRequestOpen), own(record.PullRequestMerged), own(record.PullRequestClosed)
	nextChange := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ClearChangeGeneration(ctx, tx, "CAPTURE-1", 1)
	}
	// The issue's own open pull request recorded at ownPushedOverHead, while GitHub answers ownHead:
	// the record has not caught up with a push yet.
	const ownPushedOverHead = "0b0e000000000000000000000000000000000002"
	ownBehind := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
			Number: ownPullRequest, Branch: "legion/CAPTURE-1", HeadSHA: ownPushedOverHead, Failing: []string{}, Generation: 1})
	}
	assigned := assignReview("CAPTURE-1", 42, assignedHead)
	for _, tc := range []struct {
		name       string
		writes     []recordWrite
		github     string
		head, base string
		waits      bool
		refuses    []string
	}{
		{name: "control: no pull request and no assignment", github: assignedHead},
		{name: "an assignment", writes: []recordWrite{assigned}, github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment of another issue", writes: []recordWrite{assignReview("CAPTURE-2", 42, assignedHead)}, github: assignedHead},
		{name: "an assignment whose pull request GitHub answers at another head, of a launch that records no raise", writes: []recordWrite{assigned},
			github: assignedMovedHead, head: assignedHead, refuses: []string{assignedMovedHead, assignedHead, "assign_review"}},
		{name: "the issue's own pull request GitHub answers at another head", writes: []recordWrite{ownBehind},
			github: assignedHead, head: ownPushedOverHead, waits: true},
		{name: "an assignment beside the issue's own open pull request", writes: []recordWrite{ownOpen, assigned},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "an assignment beside the issue's own merged pull request", writes: []recordWrite{ownMerged, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)},
			github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment beside the issue's own pull request closed unmerged", writes: []recordWrite{ownClosed, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)},
			github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment written before the issue's own pull request opened and merged", writes: []recordWrite{assigned, ownMerged},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "the issue's own merged pull request and no assignment", writes: []recordWrite{ownMerged},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "an assignment a next change cleared", writes: []recordWrite{assigned, nextChange}, github: assignedHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedAssignedReview(t, pool, tc.writes...)
			w := readRuntime(pool, assignedReviewGitHub(t, tc.github), quietLogger())
			if head, err := w.reviewHead(t.Context(), "CAPTURE-1", captureReviewClaim); err != nil || head != tc.head {
				t.Fatalf("the head that fences delivery to CAPTURE-1's reviewer = %q, %v; want %q", head, err, tc.head)
			}
			head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", captureReviewClaim, time.Time{})
			switch {
			case tc.head == "":
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a refusal that is no wait", base, head, err)
				}
			case tc.waits:
				if !errors.Is(err, supervise.ErrLaunchWaits) || base != "" || head != tc.head {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a wait at the recorded head %s", base, head, err, tc.head)
				}
			case len(tc.refuses) > 0:
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || base != "" || head == assignedMovedHead {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a refusal that is no wait, never at GitHub's head %s", base, head, err, assignedMovedHead)
				}
				for _, said := range tc.refuses {
					if !strings.Contains(err.Error(), said) {
						t.Errorf("the refusal %q does not say %q", err, said)
					}
				}
			case err != nil || head != tc.head || base != tc.base:
				t.Fatalf("the reviewer's launch = %q..%q, %v; want %s..%s", base, head, err, tc.base, tc.head)
			}
		})
	}
}

// commitsBetweenReads is a record store that, once, after the launch read's read of the reviewer's
// own pull request and before its read of the assignment, commits writes on another connection of
// pool. The reviewer has no run, so its own pull request is the issue's merge pull request
// (record.ReviewerPullRequestRow).
type commitsBetweenReads struct {
	record.Store
	t      *testing.T
	pool   *store.Pool
	writes []recordWrite
	done   bool
}

func (c *commitsBetweenReads) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	pr, err := c.Store.MergePullRequestRow(ctx, tx, issue)
	if !c.done && len(c.writes) > 0 {
		c.done = true
		writeRecords(c.t, c.pool, c.writes...)
	}
	return pr, err
}

// The launch read is one snapshot of the record: the issue's own open pull request and an
// assignment, both committed between its two reads, give neither, the state before them, and the
// next read gives the own pull request. Read at two snapshots, the first read answered the
// assignment, a state no snapshot held. The control commits nothing between the reads.
func TestTheLaunchReadIsOneSnapshot(t *testing.T) {
	t.Parallel()
	ownOpen := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
			Number: ownPullRequest, Branch: "legion/CAPTURE-1", HeadSHA: ownHead, Failing: []string{}, Generation: 1})
	}
	for _, tc := range []struct {
		name          string
		writes        []recordWrite
		first, second string
	}{
		{name: "control: nothing commits between the reads"},
		{name: "the own pull request and an assignment commit between the reads", writes: []recordWrite{ownOpen, assignReview("CAPTURE-1", 42, assignedHead)},
			second: ownHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedAssignedReview(t, pool)
			w := readRuntime(pool, assignedReviewGitHub(t, assignedHead), quietLogger())
			w.records = &commitsBetweenReads{Store: w.records, t: t, pool: pool, writes: tc.writes}
			first, err := w.reviewHead(t.Context(), "CAPTURE-1", captureReviewClaim)
			if err != nil || first != tc.first {
				t.Fatalf("the first read = %q, %v; want %q (own head %s, assigned %s)", first, err, tc.first, ownHead, assignedHead)
			}
			if second, err := w.reviewHead(t.Context(), "CAPTURE-1", captureReviewClaim); err != nil || second != tc.second {
				t.Fatalf("the next read = %q, %v; want %q", second, err, tc.second)
			}
		})
	}
}

// reviewerOfTaskB records CAPTURE-1 at generation 1 whose plan holds tasks a and b, a needing b so
// a merges, each with an implementer's step and a reviewer's, b's reviewer the agent reviewer-2,
// whose run of b's review step stands open. It answers the pool and each task's branch.
func reviewerOfTaskB(t *testing.T) (*store.Pool, map[string]string) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	branchOf := map[string]string{}
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.PutStanding(ctx, tx, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "CAPTURE-1",
			Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"},
			record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)}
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
		b := storedTaskID(t, tx, records, "CAPTURE-1", 1, "b")
		review := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		if err := records.MoveTask(ctx, tx, b, review, record.TaskRunning); err != nil {
			return err
		}
		_, err := records.StartRun(ctx, tx, b, review, record.RunStart{Claim: reviewerTwo, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: 1},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "b", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
					Agent: string(reviewerTwo), Generation: 1, StartedAt: &v.GivenAt}
			}})
		return err
	})
	return pool, branchOf
}

// reviewerTwo is CAPTURE-1's agent reviewer-2, the reviewer of task b (reviewerOfTaskB).
const reviewerTwo claim.Token = "legion-capture-capture-1-reviewer-2"

// The own pull request an assignment is read beside is the reviewer's: the pull request of its
// run's task, not the issue's merge pull request, which is another task's. reviewer-2 runs b's
// review; a, which needs b, merges. With b holding no pull request, reviewer-2 reads an assignment
// written beside none, though a's pull request, the merge's, is open. Once b's pull request opens,
// reviewer-2 reviews it; and once it merged after an assignment written beside none, reviewer-2
// reviews b's merged head, not the assignment, as an issue's own pull request that opened and
// merged after an assignment hides it. The control is the binding read as the issue's merge pull
// request (MergePullRequestRow in place of record.ReviewerPullRequestRow's number): the first case
// reads none and the last the assignment.
func TestAnAssignmentIsReadBesideTheReviewersTaskPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		writes func(branchOf map[string]string) []recordWrite
		head   string
	}{
		{name: "b holds no pull request while a's, the merge's, is open", head: assignedHead,
			writes: func(branchOf map[string]string) []recordWrite {
				return []recordWrite{putPullRequest(openOn(86, branchOf["a"], ownHead)), assignReview("CAPTURE-1", 42, assignedHead)}
			}},
		{name: "b's pull request is open", head: "b0000000000000000000000000000000000000b1",
			writes: func(branchOf map[string]string) []recordWrite {
				return []recordWrite{assignReview("CAPTURE-1", 42, assignedHead), putPullRequest(openOn(43, branchOf["b"], "b0000000000000000000000000000000000000b1"))}
			}},
		{name: "b's pull request opened and merged after the assignment", head: "b0000000000000000000000000000000000000b1",
			writes: func(branchOf map[string]string) []recordWrite {
				merged := openOn(43, branchOf["b"], "b0000000000000000000000000000000000000b1")
				merged.State, merged.MergeSHA = record.PullRequestMerged, strings.Repeat("e", 40)
				return []recordWrite{assignReview("CAPTURE-1", 42, assignedHead), putPullRequest(openOn(43, branchOf["b"], "b0000000000000000000000000000000000000b1")),
					putPullRequest(merged)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, branchOf := reviewerOfTaskB(t)
			for _, write := range tc.writes(branchOf) {
				writeRecords(t, pool, write)
			}
			w := readRuntime(pool, "", quietLogger())
			if head, err := w.reviewHead(t.Context(), "CAPTURE-1", reviewerTwo); err != nil || head != tc.head {
				t.Fatalf("%s reviews %q, %v; want %q", reviewerTwo, head, err, tc.head)
			}
		})
	}
}

// putPullRequest is the write of pr.
func putPullRequest(pr record.PullRequest) recordWrite {
	return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, pr)
	}
}
