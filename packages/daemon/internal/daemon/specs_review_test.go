package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestATesterPreparesTheSelectedRevisionWithoutReviewAncestry(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	if err := os.Remove(filepath.Join(f.working.Clone, ".git", "objects", f.ancestor[:2], f.ancestor[2:])); err != nil {
		t.Fatal(err)
	}
	spec, err := f.spawn(claim.RoleTester)
	if err != nil {
		t.Fatalf("tester preparation failed at its available revision: %v", err)
	}
	if spec.Env[workspace.ReviewHeadEnv] != f.head || spec.Env[workspace.ReviewBaseEnv] != "" {
		t.Fatalf("tester launch carries %q..%q, want only selected revision %s",
			spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], f.head)
	}
	data, err := workspace.ReadReviewFile(t.Context(), procgroup.NoReaper, spec.Env[workspace.ReviewGitExecEnv], f.working.Dir,
		spec.Env[workspace.ReviewHeadEnv], "notes.txt")
	if err != nil || string(data) != "head\n" {
		t.Fatalf("tester read at its selected revision = %q, %v, want the head's file", data, err)
	}
}

func TestAReviewerStillReadsTheSelectedPullRequestRange(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	spec, err := f.spawn(claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Env[workspace.ReviewHeadEnv] != f.head || spec.Env[workspace.ReviewBaseEnv] != f.base {
		t.Fatalf("reviewer launch carries %q..%q, want recorded base %s and selected head %s",
			spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], f.base, f.head)
	}
	diff, err := workspace.ReadReviewPullDiff(t.Context(), procgroup.NoReaper, spec.Env[workspace.ReviewGitExecEnv], f.working.Dir,
		spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], "")
	if err != nil || diff.From != f.ancestor || !strings.Contains(string(diff.Patch), "\n-ancestor\n+head\n") {
		t.Fatalf("reviewer diff = %q from %q, %v, want the selected pull request's change", diff.Patch, diff.From, err)
	}
}

func TestAHostReviewerCanReadBothRecordedSnapshotsWithoutAncestry(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	if err := os.Remove(filepath.Join(f.working.Clone, ".git", "objects", f.ancestor[:2], f.ancestor[2:])); err != nil {
		t.Fatal(err)
	}
	spec, err := f.spawn(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("prepare the recorded base and head with their common ancestor absent: %v", err)
	}
	if spec.Env[workspace.ReviewBaseEnv] != f.base || spec.Env[workspace.ReviewHeadEnv] != f.head {
		t.Fatal("the launch did not supply both recorded snapshots")
	}
	if got := spec.Env[workspace.ReviewBaseRefEnv]; got != "main" {
		t.Fatalf("recorded base branch = %q, want main", got)
	}
	if got := spec.Env[workspace.ReviewFetchRepoEnv]; got != "renamed/widgets" {
		t.Fatalf("worker historical fetch repository = %q, want the served repository", got)
	}
	for _, snapshot := range []struct{ id, file string }{{f.base, "base\n"}, {f.head, "head\n"}} {
		data, err := workspace.ReadReviewFile(t.Context(), procgroup.NoReaper, spec.Env[workspace.ReviewGitExecEnv],
			f.working.Dir, snapshot.id, "notes.txt")
		if err != nil || string(data) != snapshot.file {
			t.Fatalf("read at recorded commit %s = %q, %v, want %q", snapshot.id, data, err, snapshot.file)
		}
	}
	t.Logf("host launch exposes base %s and head %s while their common ancestor %s is absent", f.base, f.head, f.ancestor)
	_, err = workspace.ReadReviewPullDiff(t.Context(), procgroup.NoReaper, spec.Env[workspace.ReviewGitExecEnv], f.working.Dir, f.base, f.head, "")
	if err == nil || !strings.Contains(err.Error(), f.ancestor) {
		t.Fatalf("diff with missing history = %v, want the absent ancestor %s", err, f.ancestor)
	}
}

func TestHostReviewUsesItsConfirmedComparisonWithoutInterveningHistory(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	git := f.builder.reviewGit
	runner := fixturegit.Isolated(t, t.TempDir())
	runner.Run(f.working.Clone, git, "checkout", "--quiet", "--detach", f.head)
	if err := os.WriteFile(filepath.Join(f.working.Clone, "notes.txt"), []byte("head\nfinished\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner.Run(f.working.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qam", "Finish review")
	head := runner.Run(f.working.Clone, git, "rev-parse", "HEAD")
	want := runner.Out(f.working.Clone, git, "diff", "--full-index", "--no-renames", f.ancestor, head)
	if !strings.Contains(want, "\n-ancestor\n+head\n+finished\n") {
		t.Fatalf("control: expected a full patch from the actual merge base, got %s", want)
	}
	if err := os.Remove(filepath.Join(f.working.Clone, ".git", "objects", f.head[:2], f.head[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Try(f.working.Clone, git, "merge-base", f.base, head); err == nil {
		t.Fatal("control: ordinary Git still has the intervening commit")
	}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	const repo = "acme/widgets"
	ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
		Definition: dispatch.WorkflowTask{Role: "reviewer"},
		Placement:  report.Placement{Repository: repo, Revision: head, PullRequest: 7}, ConfirmedReviewBase: &f.base,
		ReviewComparison: &report.ReviewComparison{Repository: repo, RepositoryID: 47, PullRequest: 7,
			Base: f.base, Head: head, MergeBase: f.ancestor, State: "proved"},
	})
	spec, err := f.builder.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: claim.RoleReviewer})
	if err != nil {
		t.Fatal(err)
	}
	env := make([]string, 0, len(spec.Env))
	for name, val := range spec.Env {
		env = append(env, name+"="+val)
	}
	got, err := workspace.ReadWorkerReviewPullDiff(ctx, procgroup.NoReaper, spec.Env[workspace.ReviewGitExecEnv], f.working.Dir,
		spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], "", env)
	if err != nil || got.From != f.ancestor || string(got.Patch) != want {
		t.Fatalf("first diff in the host review's environment = %q from %s, %v; want Git's full patch", got.Patch, got.From, err)
	}
}

func TestAHostReviewDoesNotUseTheBaseOfADifferentHead(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	f.pull.Head = f.ancestor
	spec, err := f.spawn(claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if spec.ReviewHead != f.head || spec.ReviewBase != "" || spec.ReviewBaseRef != "" {
		t.Fatalf("review launch carries %q..%q, want selected head %s with no base from a different head",
			spec.ReviewBase, spec.ReviewHead, f.head)
	}
}

func TestAReviewWithOnlyABaseBranchCarriesTheBranchButNoCommit(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	f.pull.BaseCommit = ""
	spec, err := f.spawn(claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if spec.ReviewHead != f.head || spec.ReviewBase != "" || spec.Env[workspace.ReviewBaseRefEnv] != "main" {
		t.Fatalf("review with branch-only metadata got head %q, base %q, ref %q",
			spec.ReviewHead, spec.ReviewBase, spec.Env[workspace.ReviewBaseRefEnv])
	}
}

func TestAnOwnerRunningAReviewReceivesTheRecordedRange(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	for _, definition := range []dispatch.WorkflowTask{
		{Role: string(claim.RoleReviewer), Agent: "owner"},
		{Role: "critic", Type: string(planwords.TypeReview), Agent: "owner"},
	} {
		t.Run(definition.Role, func(t *testing.T) {
			spec, err := f.spawnTask(claim.RoleArchitect, definition)
			if err != nil {
				t.Fatal(err)
			}
			if spec.Env[workspace.ReviewHeadEnv] != f.head || spec.Env[workspace.ReviewBaseEnv] != f.base {
				t.Fatalf("owner reviewing as %s carries %q..%q, want recorded base %s and selected head %s",
					definition.Role, spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv], f.base, f.head)
			}
		})
	}
}

func TestHostTaskPreparationUsesTheDispatchReviewRole(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, true)
	for _, tc := range []struct {
		role     claim.Role
		roleType string
		base     string
	}{
		{role: "critic", roleType: "reviewing", base: f.base},
		{role: claim.RoleTester, roleType: "review"},
		{role: "acceptance", roleType: "review"},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			spec, err := f.spawnTask(claim.RoleArchitect, dispatch.WorkflowTask{
				Role: string(tc.role), Type: tc.roleType, Agent: "owner",
			})
			if err != nil {
				t.Fatal(err)
			}
			if spec.ReviewHead != f.head || spec.ReviewBase != tc.base {
				t.Fatalf("%s of type %s got base %q and head %q, want base %q and head %q",
					tc.role, tc.roleType, spec.ReviewBase, spec.ReviewHead, tc.base, f.head)
			}
		})
	}
}

func TestASandboxTesterKeepsTheCheckoutInputsOfItsWorkerImage(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, false)
	spec, err := f.spawn(claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if spec.ReviewHead != f.head || spec.ReviewBase != f.base || !spec.ReviewCheckoutOnly || spec.ReviewBaseRef != "" {
		t.Fatalf("sandbox tester launch carries %q..%q with checkout-only %t, want the compatibility pair and checkout-only",
			spec.ReviewBase, spec.ReviewHead, spec.ReviewCheckoutOnly)
	}
}

func TestSandboxWorktreeCheckCarriesConfirmedPlacement(t *testing.T) {
	t.Parallel()
	f := newSelectedReviewRange(t, false)
	const issue = "S1-2"
	f.builder.runtimeName = "kubernetes"
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		token, err := claim.NewToken("s1", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
			Definition: dispatch.WorkflowTask{Role: string(role)},
			Placement:  report.Placement{Workspace: "worktree", PlaceKey: "joined-check", Repository: f.working.Repo.String(), Revision: f.head},
			Snapshot:   dispatch.WorkflowSnapshot{Issue: issue},
		})
		spec, err := f.builder.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if spec.TaskWorktree == nil || spec.TaskWorktree.Name == "" || spec.TaskWorktree.Revision != f.head || spec.ReviewHead != f.head {
			t.Errorf("sandbox %s got worktree %+v and head %q, want a separate checkout of %s", role, spec.TaskWorktree, spec.ReviewHead, f.head)
		}
	}
}

type selectedReviewRange struct {
	working   workspace.Workspace
	builder   specs
	ancestor  string
	base      string
	head      string
	pull      *dispatch.WorkflowPull
	spawn     func(claim.Role) (runtime.SpawnSpec, error)
	spawnTask func(claim.Role, dispatch.WorkflowTask) (runtime.SpawnSpec, error)
}

func newSelectedReviewRange(t *testing.T, hostWorkspaces bool) selectedReviewRange {
	t.Helper()
	return newSelectedReviewRangeInFormat(t, hostWorkspaces, "sha1")
}

func newSelectedReviewRangeInFormat(t *testing.T, hostWorkspaces bool, format string) selectedReviewRange {
	t.Helper()
	const issue = "S1-2"
	state := t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	working := workspaceOf(t, state, repo, issue)
	if err := os.MkdirAll(working.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	fixture := fixturegit.Isolated(t, t.TempDir())
	init := append(fixturegit.InitWorkTree("", "main"), "--object-format="+format)
	init[0] = git
	fixture.Run(working.Clone, init...)
	commit := func(content string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(working.Clone, "notes.txt"), []byte(content+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixture.Run(working.Clone, git, "add", "notes.txt")
		fixture.Run(working.Clone, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "-qm", content)
		return fixture.Run(working.Clone, git, "rev-parse", "HEAD")
	}
	ancestor, base := commit("ancestor"), commit("base")
	fixture.Run(working.Clone, git, "checkout", "-qb", "review", ancestor)
	head := commit("head")
	fixture.Run(working.Clone, git, "worktree", "add", "--detach", working.Dir, base)
	composer, err := prompts.New(state)
	if err != nil {
		t.Fatal(err)
	}
	var pull dispatch.WorkflowPull
	row := fmt.Sprintf(`{"repository":%q,"number":7,"base":"main","base_commit":%q,"head":%q}`, repo.String(), base, head)
	if err := json.Unmarshal([]byte(row), &pull); err != nil {
		t.Fatal(err)
	}
	s := specs{
		stateDir: state, project: "s1", prompts: composer, appOwners: noAppOwners, hostWorkspaces: hostWorkspaces, reviewGit: git,
		reviewFetchRepo: func(ghrepo.Repository) ghrepo.Repository { return ghrepo.MustParse("renamed/widgets") },
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		prepareReview: func(ctx context.Context, _ string, _ ghrepo.Repository, _, base, head string) error {
			return (ownActs{path: filepath.Dir(git) + ":" + os.Getenv("PATH")}).PrepareReview(ctx, state,
				reviewObjects{located: working, git: git, base: base, head: head, store: workspace.CloneLock(working.Clone)}, reviewOrigin{}, paneuser.Lines{})
		},
	}
	spawnTask := func(role claim.Role, definition dispatch.WorkflowTask) (runtime.SpawnSpec, error) {
		t.Helper()
		token, err := claim.NewToken("s1", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withTaskLaunch(t.Context(), taskLaunchSpec{
			Definition: definition,
			Placement:  report.Placement{Repository: repo.String(), Revision: head, PullRequest: 7},
			Snapshot: dispatch.WorkflowSnapshot{
				Issue: issue, PullRequests: []dispatch.WorkflowPull{pull},
			},
		})
		return s.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: role})
	}
	return selectedReviewRange{
		working: working, builder: s, ancestor: ancestor, base: base, head: head, pull: &pull, spawnTask: spawnTask,
		spawn: func(role claim.Role) (runtime.SpawnSpec, error) {
			return spawnTask(role, dispatch.WorkflowTask{Role: string(role)})
		},
	}
}

func requirePlanCriticLaunch(t *testing.T, what string, spec runtime.SpawnSpec, marker string) {
	t.Helper()
	if spec.Model != "m-plan" || !spec.PlanRole {
		t.Errorf("%s launches on the model %q as the plan's role %t, want m-plan as the plan's role", what, spec.Model, spec.PlanRole)
	}
	composed, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatalf("%s: compose the launch prompt: %v", what, err)
	}
	if !strings.Contains(composed, marker) {
		t.Errorf("%s's launch prompt holds no marker %q of the plan's prompt", what, marker)
	}
}

const (
	assignedHead      = "a5519e0d0000000000000000000000000000a5ed"
	assignedMovedHead = "a5519e0d0000000000000000000000000000b0ed"
	ownHead           = "0b0e000000000000000000000000000000000001"
	assignedBase      = "ba5e000000000000000000000000000000000042"
	ownPullRequest    = 86
	ownBase           = "ba5e000000000000000000000000000000000086"
)

type recordWrite func(ctx context.Context, tx pgx.Tx, records record.Store) error

func seedAssignedReview(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	issues := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: key, Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Reviewing); err != nil {
				return err
			}
		}
		return nil
	}
	writeRecords(t, pool, append([]recordWrite{issues}, writes...)...)
}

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
