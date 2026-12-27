package daemon

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHostReviewerUsesCompiledGitBehindTheWorkspaceWrapper(t *testing.T) {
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
		reviewCommits: func(_ context.Context, issue string, _ claim.Role, _ claim.Token, _ time.Time) (string, string, error) {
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
	want := runner.Out(f.working.Clone, git, "diff", "--no-renames", f.ancestor, head)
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

func TestAnExactReviewWaitsForItsRetainedWorkersCommitFormat(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	sha1 := newSelectedReviewRange(t, false)
	sha256 := newSelectedReviewRangeInFormat(t, false, "sha256")
	if len(sha1.base) != 40 || len(sha1.head) != 40 || len(sha256.base) != 64 || len(sha256.head) != 64 {
		t.Fatal("fixtures did not create distinct SHA-1 and SHA-256 ranges")
	}
	for _, tc := range []struct {
		name        string
		role        claim.Role
		definition  dispatch.WorkflowTask
		worker      int
		wait        string
		sha256      bool
		branchOnly  bool
		wantBaseRef string
	}{
		{name: "reviewer on old worker", role: claim.RoleReviewer, definition: dispatch.WorkflowTask{Role: "reviewer"}, worker: 240, sha256: true, wait: "64-digit", wantBaseRef: "main"},
		{name: "owner on old worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "reviewer", Agent: "owner"}, worker: 240, sha256: true, wait: "64-digit", wantBaseRef: "main"},
		{name: "owner custom review on old worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "critic", Type: "reviewing", Agent: "owner"}, worker: 240, sha256: true, wait: "64-digit", wantBaseRef: "main"},
		{name: "ordinary architect on old worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "architect", Agent: "owner"}, worker: 240, sha256: true},
		{name: "owner custom review on capable worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "critic", Type: "reviewing", Agent: "owner"}, worker: 245, sha256: true, wantBaseRef: "main"},
		{name: "complete SHA-1 review on old worker", role: claim.RoleReviewer, definition: dispatch.WorkflowTask{Role: "reviewer"}, worker: 240, wantBaseRef: "main"},
		{name: "built-in SHA-1 review without a base on old worker", role: claim.RoleReviewer, definition: dispatch.WorkflowTask{Role: "reviewer"}, worker: 240, branchOnly: true, wait: "without a recorded base", wantBaseRef: "main"},
		{name: "owner SHA-1 review without a base on old worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "reviewer", Agent: "owner"}, worker: 240, branchOnly: true, wait: "without a recorded base", wantBaseRef: "main"},
		{name: "custom SHA-1 review without a base after SHA-256 support", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "critic", Type: "reviewing", Agent: "owner"}, worker: 245, branchOnly: true, wait: "without a recorded base", wantBaseRef: "main"},
		{name: "SHA-256 review without a base on worker that supports pairs", role: claim.RoleReviewer, definition: dispatch.WorkflowTask{Role: "reviewer"}, worker: 245, sha256: true, branchOnly: true, wait: "without a recorded base", wantBaseRef: "main"},
		{name: "SHA-1 review without a base on capable worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "reviewer", Agent: "owner"}, worker: 250, branchOnly: true, wantBaseRef: "main"},
		{name: "ordinary architect without a base on old worker", role: claim.RoleArchitect, definition: dispatch.WorkflowTask{Role: "architect", Agent: "owner"}, worker: 240, branchOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			claimToken := mustClaimToken(t, issue, tc.role)
			f := sha1
			if tc.sha256 {
				f = sha256
			}
			pull := *f.pull
			if tc.branchOnly {
				pull.BaseCommit = ""
			}
			definition := tc.definition
			definition.Repository, definition.PullRequest = pull.Repository, pull.Number
			builder := f.builder
			builder.project = "legion"
			builder.repository = func(context.Context, string) (launchRepository, error) {
				return launchRepository{Repo: ghrepo.MustParse(pull.Repository), DefaultBranch: "main"}, nil
			}
			spawnCtx := withTaskLaunch(ctx, taskLaunchSpec{
				Definition: definition,
				Placement:  report.Placement{Repository: pull.Repository, PullRequest: pull.Number, Revision: f.head},
				Snapshot:   dispatch.WorkflowSnapshot{Issue: issue, PullRequests: []dispatch.WorkflowPull{pull}},
			})
			spec, err := builder.SpawnSpec(spawnCtx, supervise.Claim{Token: claimToken, Project: "legion", Issue: issue, Tree: issue, Role: tc.role})
			if err != nil {
				t.Fatal(err)
			}
			if spec.ReviewHead != f.head || spec.ReviewBase != pull.BaseCommit {
				t.Fatalf("native launch provided %q..%q, want %q..%q", spec.ReviewBase, spec.ReviewHead, pull.BaseCommit, f.head)
			}
			if spec.ReviewBaseRef != tc.wantBaseRef {
				t.Fatalf("launch provided base branch %q, want %q", spec.ReviewBaseRef, tc.wantBaseRef)
			}
			spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role, spec.Generation, spec.BootToken =
				claimToken, "legion", issue, issue, tc.role, 2, "second-start"

			api := newIssueSandboxAPI()
			url := api.serve(t)
			api.run(t)
			opts := issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
			opts.BootTimeout, opts.TerminationGrace = 500*time.Millisecond, 100*time.Millisecond
			opts.Contracts = sandbox.Contracts{Daemon: tc.worker, Floor: 230, FirstFloor: 219, SHA256ReviewHeads: 245, HeadOnlyReviewStart: 250}
			creator, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
			if err != nil {
				t.Fatal(err)
			}
			first := spec
			first.Generation, first.BootToken = 1, "first-start"
			first.ReviewHead, first.ReviewBase, first.ReviewBaseRef = "", "", ""
			if _, err := creator.Spawn(ctx, first); err == nil || !strings.Contains(err.Error(), "wait for its role launcher") {
				t.Fatalf("create the fixture's Sandbox = %v, want the pod with bound launchers to wait for its role launcher", err)
			}
			name := sandbox.SandboxName(claimToken)
			pod, found := api.controllerSandboxPodOf(name)
			if !found || pod.uid == "" {
				t.Fatal("the first launch left no live pod for the next launch to retain")
			}
			podUID := pod.uid
			opts.Contracts.Daemon = 250
			keeper, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
			if err != nil {
				t.Fatal(err)
			}
			_, err = keeper.Spawn(ctx, spec)
			var wait *runtime.AwaitingPodRound
			if tc.wait != "" {
				if !errors.As(err, &wait) || !wait.ReviewWorker || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != podUID ||
					!strings.Contains(wait.Reason, tc.wait) {
					t.Fatalf("launch from the exact %s task into retained pod %s = %v, want a review worker wait for %q",
						definition.Role, podUID, err, tc.wait)
				}
			} else if err == nil || !strings.Contains(err.Error(), "wait for its role launcher") {
				t.Fatalf("launch from the exact %s task into retained pod %s = %v, want it to pass the capability check and reach its role launcher",
					definition.Role, podUID, err)
			}
			if pod, found := api.controllerSandboxPodOf(name); !found || pod.uid != podUID {
				t.Fatalf("the second launch did not retain pod %s, current pod = %s", podUID, pod.uid)
			}
		})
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

func TestAPlanReviewRoleLaunchesWithTheCommitsItReviews(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	const marker = "plan-critic-prompt-7f3c"
	for _, tc := range []struct {
		name    string
		planned planwords.Type
		issue   string
		reviews bool
	}{
		{name: "a review role of the plan", planned: planwords.TypeReview, issue: "S1-2", reviews: true},
		{name: "a testing role of the plan", planned: planwords.TypeTesting, issue: "S1-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ensured, headsRead []string
			s := planCriticSpecs(t, "s1", "S1-2", tc.planned, marker,
				func(_ context.Context, issue string, _ claim.Role, _ claim.Token, _ time.Time) (string, string, error) {
					headsRead = append(headsRead, issue)
					return head, base, nil
				}, &ensured)
			token, err := claim.NewToken("s1", tc.issue, "critic")
			if err != nil {
				t.Fatal(err)
			}
			spec, err := s.SpawnSpec(t.Context(), supervise.Claim{Token: token, Issue: tc.issue, Tree: "S1-1", Role: "critic"})
			if err != nil {
				t.Fatalf("SpawnSpec of the critic on %s: %v", tc.issue, err)
			}
			if tc.reviews {
				if spec.ReviewHead != head || spec.ReviewBase != base || !slices.Equal(headsRead, []string{tc.issue}) {
					t.Errorf("the critic's spec names %s..%s after reading the heads of %q, want %s..%s read once for %s", spec.ReviewBase, spec.ReviewHead, headsRead, base, head, tc.issue)
				}
				if want := []string{tc.issue + " " + base + ".." + head}; !slices.Equal(ensured, want) {
					t.Errorf("the critic's launch prepared %q, want %q, as the reviewer's does", ensured, want)
				}
				if spec.Env[workspace.ReviewHeadEnv] != head || spec.Env[workspace.ReviewBaseEnv] != base || spec.Env[workspace.ReviewGitExecEnv] != "/usr/bin/git" {
					t.Errorf("the critic is told %s=%q, %s=%q and %s=%q, want the reviewer's recorded commits and Git",
						workspace.ReviewHeadEnv, spec.Env[workspace.ReviewHeadEnv], workspace.ReviewBaseEnv, spec.Env[workspace.ReviewBaseEnv],
						workspace.ReviewGitExecEnv, spec.Env[workspace.ReviewGitExecEnv])
				}
			} else {
				if spec.ReviewHead != "" || spec.ReviewBase != "" || len(headsRead) != 0 || len(ensured) != 0 {
					t.Errorf("the critic's spec names %s..%s after reading the heads of %q and preparing %q, want none", spec.ReviewBase, spec.ReviewHead, headsRead, ensured)
				}
				for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewGitExecEnv} {
					if value, told := spec.Env[name]; told {
						t.Errorf("the critic is told %s=%q, which a review role alone is told", name, value)
					}
				}
			}
			requirePlanCriticLaunch(t, "the plan's critic", spec, marker)
		})
	}
}

func planCriticSpecs(t *testing.T, project, issue string, planned planwords.Type, marker string,
	reviewCommits func(context.Context, string, claim.Role, claim.Token, time.Time) (string, string, error), prepared *[]string) specs {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	return specs{
		stateDir: t.TempDir(), project: project, prompts: composer, appOwners: noAppOwners,
		planRole:      planRoleOn(issue, record.PlanRole{Role: "critic", Type: planned, Model: "m-plan", Prompt: "# Critic\n\n" + marker}),
		reviewCommits: reviewCommits,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		prepareReview: func(_ context.Context, issue string, _ ghrepo.Repository, _, base, at string) error {
			*prepared = append(*prepared, issue+" "+base+".."+at)
			return nil
		},
		reviewGit: "/usr/bin/git",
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

func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	if head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim, time.Time{}); !errors.Is(err, supervise.ErrNoReviewPullRequest) ||
		errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
		t.Fatalf("review launch without a pull request = %q..%q, %v; want a refusal that is no wait", base, head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}

func TestAnIdlePreImplementationCriticFollowsOnlyItsOwnTasksLaterPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "b", openOn(42, "legion/CAPTURE-1", "head-a"))
	records := record.NewStore()
	token, err := claim.NewToken("capture", "CAPTURE-1", "critic")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := records.LatestRun(ctx, tx, "CAPTURE-1", record.TaskPlace{Kind: record.PlaceStep, Position: 2}.StepPlace("b"))
		if err != nil {
			return err
		}
		if found && run.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update plan_steps set role = case position when 1 then 'critic' else 'implementer' end
			where issue = 'CAPTURE-1' and generation = 1 and task = 'b' and position in (1, 2)`); err != nil {
			return err
		}
		at := time.Now().UTC()
		preliminary, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: token, StartedAt: at,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "b", Step: 1, Kind: record.PlaceStep, Role: "critic", Agent: string(token), Generation: 1, StartedAt: &at}
				}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, preliminary.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("seed the ended preliminary review: %v", err)
	}
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(ctx, "CAPTURE-1", "critic", token); err != nil || head != "" {
		t.Fatalf("before b has a PR, critic reads %q, %v; want no head, not a's", head, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, openOn(43, "legion/CAPTURE-1.b", "head-b"))
	}); err != nil {
		t.Fatal(err)
	}
	if head, err := w.reviewHead(ctx, "CAPTURE-1", "critic", token); err != nil || head != "head-b" {
		t.Fatalf("after b opens its PR, critic reads %q, %v; want b's head, not a's", head, err)
	}
}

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
		if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != "" {
			t.Fatalf("%s, which runs no step and ran b's review, reviews %q, %v while b has no pull request; want none, not the merge's head-a", token, head, err)
		}
		records := record.NewStore()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPullRequest(ctx, tx, openOn(43, branchOf["b"], "head-b"))
		}); err != nil {
			t.Fatalf("record b's pull request #43: %v", err)
		}
		if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != "" {
			t.Fatalf("%s, whose ended review run of b named no pull request, reviews %q, %v after #43 is recorded later; want none, not late-bound head-b or the merge's head-a", token, head, err)
		}
	})

	t.Run("open when its pull request was recorded", func(t *testing.T) {
		ctx := t.Context()
		_, w, _ := seed(t, true)
		if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != "head-b" {
			t.Fatalf("%s, which runs no step and ran b's review while #43 was recorded, reviews %q, %v; want b's head-b, not the merge's head-a", token, head, err)
		}
	})
}

func runStepOn(ctx context.Context, t *testing.T, tx pgx.Tx, records record.Store, task string, position int, role claim.Role, token claim.Token) error {
	t.Helper()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
	run, found, err := records.LatestRun(ctx, tx, "CAPTURE-1", place.StepPlace(task))
	if err != nil {
		return err
	}
	if found && run.Mark == record.RunOpen {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	at := time.Now().UTC()
	_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, task), place,
		record.RunStart{Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: 1},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: position, Kind: record.PlaceStep, Role: string(role),
					Agent: string(token), Generation: 1, StartedAt: &at}
			}})
	return err
}

func TestAReviewRoleReadsItsStepsTaskPullRequestHead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "b",
		openOn(86, "legion/CAPTURE-1", "issue-head"),
		openOn(87, "legion/CAPTURE-1.b", "task-head"))
	w := readRuntime(pool, "", quietLogger())
	records := record.NewStore()
	ctx := context.Background()
	reviewClaim := func(role claim.Role, agent claim.Agent) supervise.Claim {
		t.Helper()
		token, err := claim.AgentToken("capture", "CAPTURE-1", agent)
		if err != nil {
			t.Fatal(err)
		}
		return supervise.Claim{Token: token, Project: "capture", Tree: "CAPTURE-1", Issue: "CAPTURE-1", Role: role}
	}
	setReviewStep := func(role claim.Role, agent claim.Agent) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_steps set role = $1, agent = $2
				where issue = 'CAPTURE-1' and generation = 1 and task = 'b' and position = 2`, string(role), string(agent))
			if err != nil {
				return err
			}
			return runStepOn(ctx, t, tx, records, "b", 2, role, reviewClaim(role, agent).Token)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		agent := claim.Agent(role)
		if role == claim.RoleReviewer {
			agent = "reviewer-2"
		}
		setReviewStep(role, agent)
		if got, err := w.reviewHead(ctx, "CAPTURE-1", role, reviewClaim(role, agent).Token); err != nil || got != "task-head" {
			t.Fatalf("%s's review launch reads %q, %v, want its task PR's head, not issue-head", role, got, err)
		}
	}
	reviewer := reviewClaim(claim.RoleReviewer, "reviewer")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return runStepOn(ctx, t, tx, records, "a", 2, claim.RoleReviewer, reviewer.Token)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.reviewHead(ctx, "CAPTURE-1", "critic", reviewClaim("critic", "critic").Token); err != nil || got != "task-head" {
		t.Fatalf("another role's newer run changed critic's head to %q, %v", got, err)
	}
	if got, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, reviewer.Token); err != nil || got != "issue-head" {
		t.Fatalf("the reviewer's new task reads %q, %v, want issue-head", got, err)
	}

	setReviewStep(claim.RoleReviewer, "reviewer-2")
	second := reviewClaim(claim.RoleReviewer, "reviewer-2")
	if _, _, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, second.Token, time.Time{}); err == nil || !strings.Contains(err.Error(), "pull request #87") {
		t.Fatalf("the second reviewer's launch commits = %v, want the base read of its task's pull request #87", err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	critic := planRoleOn("CAPTURE-1", record.PlanRole{Role: "critic", Type: planwords.TypeReview, Prompt: "# Critic"})
	builder := specs{
		stateDir: t.TempDir(), project: "capture", prompts: composer, appOwners: noAppOwners,
		reviewCommits: func(ctx context.Context, issue string, role claim.Role, token claim.Token, _ time.Time) (string, string, error) {
			head, err := w.reviewHead(ctx, issue, role, token)
			return head, "", err
		},
		planRole: critic,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
	}
	launchHead := func(c supervise.Claim, want string) {
		t.Helper()
		spec, err := builder.SpawnSpec(ctx, c)
		if err != nil || spec.ReviewHead != want {
			t.Fatalf("%s's launch head = %q, %v; want %q", c.Token, spec.ReviewHead, err, want)
		}
	}
	launchHead(reviewer, "issue-head")
	launchHead(second, "task-head")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	launchHead(reviewer, "issue-head")
	launchHead(second, "task-head")
	wrongRole := second
	wrongRole.Role = "critic"
	launchHead(wrongRole, "")
	if head, base, err := w.reviewCommits(ctx, "CAPTURE-1", "critic", second.Token, time.Time{}); err != nil || head != "" || base != "" {
		t.Fatalf("launch commits of a critic claim whose run is of a step of another role = %q..%q, %v; want none, unread", base, head, err)
	}
}

func TestAPlanReviewRoleReadsItsStepsTaskPullRequestHead(t *testing.T) {
	t.Parallel()
	const issueHead = "1111111111111111111111111111111111111111"
	const taskHead = "2222222222222222222222222222222222222222"
	const base = "3333333333333333333333333333333333333333"
	const marker = "plan-critic-prompt-5d1e"
	pool := isolatedOutboxPool(t)
	issuePR, taskPR := openOn(86, "legion/CAPTURE-1", issueHead), openOn(87, "legion/CAPTURE-1.b", taskHead)
	seedTasks(t, pool, []string{"a", "b"}, "b", issuePR, taskPR)
	w := readRuntime(pool, reviewBasesServer(t, base, issuePR, taskPR), quietLogger())
	records := record.NewStore()
	ctx := context.Background()
	criticOf := func(agent claim.Agent) supervise.Claim {
		t.Helper()
		token, err := claim.AgentToken("capture", "CAPTURE-1", agent)
		if err != nil {
			t.Fatal(err)
		}
		return supervise.Claim{Token: token, Project: "capture", Tree: "CAPTURE-1", Issue: "CAPTURE-1", Role: "critic"}
	}
	critic, reviewerAgent := criticOf("critic"), criticOf("reviewer-2")
	setStep := func(role claim.Role, agent claim.Agent) {
		t.Helper()
		token := criticOf(agent).Token
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_steps set role = $1, agent = $2
				where issue = 'CAPTURE-1' and generation = 1 and task = 'b' and position = 2`, string(role), string(agent))
			if err != nil {
				return err
			}
			return runStepOn(ctx, t, tx, records, "b", 2, role, token)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var prepared []string
	builder := planCriticSpecs(t, "capture", "CAPTURE-1", planwords.TypeReview, marker, w.reviewCommits, &prepared)
	launch := func(what string, c supervise.Claim, head, wantBase string) runtime.SpawnSpec {
		t.Helper()
		prepared = nil
		spec, err := builder.SpawnSpec(ctx, c)
		if err != nil {
			t.Fatalf("%s: SpawnSpec of the plan's critic: %v", what, err)
		}
		if spec.ReviewHead != head || spec.ReviewBase != wantBase {
			t.Fatalf("%s: the plan's critic launches on %q..%q, want %q..%q", what, spec.ReviewBase, spec.ReviewHead, wantBase, head)
		}
		if spec.Env[workspace.ReviewHeadEnv] != head || spec.Env[workspace.ReviewBaseEnv] != wantBase {
			t.Fatalf("%s: the plan's critic is told %s=%q and %s=%q, want %q and %q", what,
				workspace.ReviewHeadEnv, spec.Env[workspace.ReviewHeadEnv], workspace.ReviewBaseEnv, spec.Env[workspace.ReviewBaseEnv], head, wantBase)
		}
		var want []string
		if head != "" {
			want = []string{"CAPTURE-1 " + wantBase + ".." + head}
		}
		if !slices.Equal(prepared, want) {
			t.Fatalf("%s: the plan's critic's launch prepared %q, want %q", what, prepared, want)
		}
		requirePlanCriticLaunch(t, what+": the plan's critic", spec, marker)
		return spec
	}

	setStep("critic", "critic")
	spec := launch("the critic's agent on its own step", critic, taskHead, base)
	if spec.Env[workspace.ReviewGitExecEnv] != "/usr/bin/git" {
		t.Errorf("the plan's critic is told %s=%q, want the Git that prepared its commits", workspace.ReviewGitExecEnv, spec.Env[workspace.ReviewGitExecEnv])
	}

	setStep(claim.RoleReviewer, "reviewer-2")
	launch("a reviewer agent on its reviewer step", reviewerAgent, "", "")

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "CAPTURE-1", 1, "b"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	launch("the critic's agent on no running step, after its run of b ended", critic, taskHead, base)
}

func reviewBasesServer(t *testing.T, base string, prs ...record.PullRequest) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		for _, pr := range prs {
			if r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", pr.Number) {
				fmt.Fprintf(w, `{"number":%d,"head":{"sha":%q},"base":{"sha":%q}}`, pr.Number, pr.HeadSHA, base)
				return
			}
		}
		http.NotFound(w, r)
	}})
}

func TestAReviewerPastItsStepReadsTheIssuesPullRequestHead(t *testing.T) {
	t.Parallel()
	const first = "1111111111111111111111111111111111111111"
	const second = "2222222222222222222222222222222222222222"
	const base = "3333333333333333333333333333333333333333"
	pool := isolatedOutboxPool(t)
	token := seedMergingReviewer(t, pool, first)
	ctx := context.Background()
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadSHA = second })
	github := reviewBasesServer(t, base, openOn(86, "legion/CAPTURE-1", second))
	w := readRuntime(pool, github, quietLogger())
	if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != second {
		t.Fatalf("the reviewer's head in merging = %q, %v; want the issue's new head %s", head, err, second)
	}
	if head, gotBase, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, token, time.Time{}); err != nil || head != second || gotBase != base {
		t.Fatalf("the reviewer's commits in merging = %q..%q, %v; want %s..%s", gotBase, head, err, base, second)
	}
}

func seedMergingReviewer(t *testing.T, pool *store.Pool, head string) claim.Token {
	t.Helper()
	seedTasks(t, pool, []string{"default"}, "default", openOn(86, "legion/CAPTURE-1", head))
	records := record.NewStore()
	ctx := context.Background()
	token, err := claim.NewToken("capture", "CAPTURE-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := records.LatestRun(ctx, tx, "CAPTURE-1", record.TaskPlace{Kind: record.PlaceStep, Position: 2}.StepPlace("default"))
		if err != nil {
			return err
		}
		if found && run.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		issue, err := records.Issue(ctx, tx, "CAPTURE-1")
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, "default"),
			record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		issue.Phase = phase.Merging
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Merging)
		return err
	}); err != nil {
		t.Fatalf("move the reviewer's task past its step into merging: %v", err)
	}
	return token
}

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

const (
	assignedHead      = "a5519e0d0000000000000000000000000000a5ed"
	assignedMovedHead = "a5519e0d0000000000000000000000000000b0ed"
	ownHead           = "0b0e000000000000000000000000000000000001"
	assignedBase      = "ba5e000000000000000000000000000000000042"
	ownPullRequest    = 86
	ownBase           = "ba5e000000000000000000000000000000000086"
)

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

func assignReview(issue string, number int, head string) recordWrite {
	return assignReviewBeside(issue, number, head, 0)
}

func assignReviewBeside(issue string, number int, head string, own int) recordWrite {
	return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1, OwnPullRequest: own,
			Repo: "acme/widgets", Number: number, Head: head, AssignedBy: "legion-CAPTURE-1-architect", AssignedAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)})
	}
}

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
		{name: "an assignment written before the issue's own pull request opened", writes: []recordWrite{assigned, ownOpen},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "an assignment beside the issue's own open pull request", writes: []recordWrite{ownOpen, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)},
			github: assignedHead, head: assignedHead, base: assignedBase},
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
			if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != tc.head {
				t.Fatalf("the head that fences delivery to CAPTURE-1's reviewer = %q, %v; want %q", head, err, tc.head)
			}
			head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim, time.Time{})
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

func TestAReviewAssignmentDoesNotReplaceASiblingTasksRunPullRequest(t *testing.T) {
	t.Parallel()
	const issue = "CAPTURE-1"
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "b",
		openOn(86, "legion/CAPTURE-1", "head-a"),
		openOn(87, "legion/CAPTURE-1.b", "head-b"))
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		_, err := tx.Exec(ctx, `update plan_tasks set merges = task in ('a', 'b'), does_not_merge = task not in ('a', 'b')
			where issue = $1 and generation = 1`, issue)
		return err
	})
	token, err := claim.AgentToken("capture", issue, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(t.Context(), issue, claim.RoleReviewer, token); err != nil || head != "head-b" {
		t.Fatalf("task b reviewer before assignment reads %q, %v, want head-b", head, err)
	}
	writeRecords(t, pool, assignReview(issue, 86, assignedHead))
	if head, err := w.reviewHead(t.Context(), issue, claim.RoleReviewer, token); err != nil || head != "head-b" {
		t.Fatalf("task b reviewer after the assignment of task a's #86 reads %q, %v, want head-b", head, err)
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
		{name: "the own pull request and an assignment commit between the reads",
			writes: []recordWrite{ownOpen, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)}, second: assignedHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedAssignedReview(t, pool)
			w := readRuntime(pool, assignedReviewGitHub(t, assignedHead), quietLogger())
			w.records = &commitsBetweenReads{Store: w.records, t: t, pool: pool, writes: tc.writes}
			first, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim)
			if err != nil || first != tc.first {
				t.Fatalf("the first read = %q, %v; want %q (own head %s, assigned %s)", first, err, tc.first, ownHead, assignedHead)
			}
			if second, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || second != tc.second {
				t.Fatalf("the next read = %q, %v; want %q", second, err, tc.second)
			}
		})
	}
}
