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
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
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
		reviewCommits: func(_ context.Context, issue string, _ claim.Role, _ claim.Token, _ time.Time) (ghrepo.Repository, string, string, error) {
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

	// Each review role the deployment defines launches as the reviewer does: the recorded commits
	// are read for it and prepared in the issue's workspace, and it is told them and their Git.
	s.hostWorkspaces = true
	cfg := config.Config{Roles: []config.Role{
		{Name: "security-reviewer", Type: planwords.TypeReview},
		{Name: "critic", Type: planwords.TypeReview},
	}}
	s.roleOf = cfg.RoleOf
	s.deployed = appauth.DeploymentApps{"security-reviewer": appauth.Review, "critic": appauth.Review}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		ensured, headsRead = nil, nil
		spec, err := launch(role)
		if err != nil {
			t.Fatalf("SpawnSpec of %s: %v", role, err)
		}
		if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review objects S1-2 acme/widgets from acme/deploy " + base + ".." + head}; !slices.Equal(ensured, want) {
			t.Errorf("%s's launch ensured %q, want %q, as the reviewer's does", role, ensured, want)
		}
		if spec.ReviewHead != head || spec.ReviewBase != base || spec.ReviewRepository != reviewed || !slices.Equal(headsRead, []string{"S1-2"}) {
			t.Errorf("%s's spec names %s..%s of %s after reading the heads of %q, want %s..%s of %s read once for S1-2", role, spec.ReviewBase, spec.ReviewHead, spec.ReviewRepository, headsRead, base, head, reviewed)
		}
		if spec.Env[workspace.ReviewHeadEnv] != head || spec.Env[workspace.ReviewBaseEnv] != base || spec.Env[workspace.ReviewGitExecEnv] != "/usr/bin/git" {
			t.Errorf("%s is told %s=%q, %s=%q and %s=%q, want the reviewer's recorded commits and Git", role,
				workspace.ReviewHeadEnv, spec.Env[workspace.ReviewHeadEnv], workspace.ReviewBaseEnv, spec.Env[workspace.ReviewBaseEnv],
				workspace.ReviewGitExecEnv, spec.Env[workspace.ReviewGitExecEnv])
		}
	}
}

// A role of type review the issue's plan defines launches as the reviewer does: the recorded
// commits are read for it once (reviewCommits) and prepared in the issue's workspace, and it is told
// them and their Git, while its launch keeps all the plan gives it: the plan's model, the plan's
// prompt, which carries a marker of the test's own into the composed prompt, and the mark of a
// role of the plan (runtime.SpawnSpec.PlanRole). Where the plan and the deployment define one name,
// the plan's type decides, both ways; on an issue whose plan defines no role of the name, the
// deployment's type decides, as it did before plans defined roles. A role that reviews nothing
// reads no commits and is told none.
func TestAPlanReviewRoleLaunchesWithTheCommitsItReviews(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	const marker = "plan-critic-prompt-7f3c"
	for _, tc := range []struct {
		name              string
		deployed, planned planwords.Type
		issue             string
		reviews, planRole bool
	}{
		{name: "a review role of the plan alone", planned: planwords.TypeReview, issue: "S1-2", reviews: true, planRole: true},
		{name: "a testing role of the plan alone", planned: planwords.TypeTesting, issue: "S1-2", planRole: true},
		{name: "the plan's review role over the deployment's testing role", deployed: planwords.TypeTesting, planned: planwords.TypeReview, issue: "S1-2", reviews: true, planRole: true},
		{name: "the plan's testing role over the deployment's review role", deployed: planwords.TypeReview, planned: planwords.TypeTesting, issue: "S1-2", planRole: true},
		{name: "the deployment's review role on an issue whose plan defines none", deployed: planwords.TypeReview, planned: planwords.TypeTesting, issue: "S1-3", reviews: true},
		{name: "the deployment's testing role on an issue whose plan defines none", deployed: planwords.TypeTesting, planned: planwords.TypeReview, issue: "S1-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ensured, headsRead []string
			cfg := config.Config{}
			if tc.deployed != "" {
				cfg.Roles = []config.Role{{Name: "critic", Type: tc.deployed, Model: "m-deployed"}}
			}
			s := planCriticSpecs(t, cfg, "s1", "S1-2", tc.planned, marker,
				func(_ context.Context, issue string, _ claim.Role, _ claim.Token, _ time.Time) (ghrepo.Repository, string, string, error) {
					headsRead = append(headsRead, issue)
					return acmeWidgets, head, base, nil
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
			if !tc.planRole {
				if spec.PlanRole || spec.Model != "m-deployed" {
					t.Errorf("the deployment's critic launches on the model %q as the plan's role %t, want m-deployed as the deployment's", spec.Model, spec.PlanRole)
				}
				return
			}
			requirePlanCriticLaunch(t, "the plan's critic", spec, marker)
		})
	}
}

// planCriticSpecs is the launch builder of a test of the plan's critic: the daemon's specs for
// project over cfg's deployment and the plan of issue, which defines critic of the type planned on
// the model m-plan with a prompt holding marker, with the repository acme/widgets at main, a review
// App's identity, a workspace on the daemon's host, reviewCommits as the reader of the commits a
// review role reviews and the Git /usr/bin/git, which each preparation of those commits in the
// issue's workspace appends to prepared as "<issue> <base>..<head>".
func planCriticSpecs(t *testing.T, cfg config.Config, project, issue string, planned planwords.Type, marker string,
	reviewCommits func(context.Context, string, claim.Role, claim.Token, time.Time) (ghrepo.Repository, string, string, error), prepared *[]string) specs {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	return specs{
		stateDir: t.TempDir(), project: project, prompts: composer, appOwners: noAppOwners,
		roleOf: cfg.RoleOf, deployed: deploymentApps(cfg.Roles),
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
		prepareReview: func(_ context.Context, issue string, _, _ ghrepo.Repository, _, base, at string) error {
			*prepared = append(*prepared, issue+" "+base+".."+at)
			return nil
		},
		reviewGit: "/usr/bin/git",
	}
}

// requirePlanCriticLaunch fails t, naming what, unless spec launches the critic as its plan
// defines it (planCriticSpecs): on the plan's model m-plan, marked as a role of the plan
// (runtime.SpawnSpec.PlanRole), its composed prompt holding marker, the plan's prompt's.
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

// Delivery can read an empty head before an issue has a pull request.
// A repository reviewer cannot launch without that record: the read refuses, and only the machine
// turns the refusal into a wait, for a first message's launch alone (supervise's reviewRefusal).
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	if _, head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim, time.Time{}); !errors.Is(err, supervise.ErrNoReviewPullRequest) ||
		errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
		t.Fatalf("review launch without a pull request = %q..%q, %v; want a refusal that is no wait", base, head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != "code" {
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
	if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != "head-b" {
		t.Fatalf("%s reviews %q, %v; want head-b", token, head, err)
	}
}

// A custom review before implementation may finish without a PR. Its idle launch follows the PR
// subsequently opened for its own task, never a sibling's. Later review runs retain their binding.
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
// The control is recordedReviewPR taking its MergePullRequestRow fallback when RunOfClaim
// found an ended run (gate its run branch on run.Mark == record.RunOpen):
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

// runStepOn starts the step at position of task of CAPTURE-1, at generation 1, under token,
// ending the run open there first: a step's worker is the claim its run stores, never a phases
// row (record.Store.RunOfClaim), and the run's role is the one the plan names at its place when
// it starts (record.Run.Role), which role names for the step's record.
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

// A review role, the reviewer or one the deployment defines, reviews the pull request of the task
// whose step its claim's run works as that role (record.Store.RunOfClaim), never another task's,
// whichever claim of the role started its run later. A claim whose run is of another task reviews
// that task's pull request. The launch is given that head (specs.reviewCommits), and the base is
// read for that same pull request (readReviewBase), which refuses a recorded head that is no full
// commit ID by its number. A claim whose run is of a step of another role reviews no head and
// reads no pull request.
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

	// Two claims of the same role keep their own heads, even when another claim's run of the role
	// started later: reviewer-2's run of b starts after the reviewer's run of a. The launch's
	// ReviewHead is the head its role-init prepares and its process reviews.
	setReviewStep(claim.RoleReviewer, "reviewer-2")
	second := reviewClaim(claim.RoleReviewer, "reviewer-2")
	// The base is read for the head's own pull request: this record's heads are no full commit IDs,
	// so the read refuses before it asks GitHub, naming the task's pull request.
	if _, _, _, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, second.Token, time.Time{}); err == nil || !strings.Contains(err.Error(), "pull request #87") {
		t.Fatalf("the second reviewer's launch commits = %v, want the base read of its task's pull request #87", err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Roles: []config.Role{{Name: "critic", Type: planwords.TypeReview}}}
	builder := specs{
		project: "capture", prompts: composer, appOwners: noAppOwners,
		reviewCommits: func(ctx context.Context, issue string, role claim.Role, token claim.Token, _ time.Time) (ghrepo.Repository, string, string, error) {
			head, err := w.reviewHead(ctx, issue, role, token)
			return acmeWidgets, head, "", err
		},
		roleOf: cfg.RoleOf,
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
	if _, head, base, err := w.reviewCommits(ctx, "CAPTURE-1", "critic", second.Token, time.Time{}); err != nil || head != "" || base != "" {
		t.Fatalf("launch commits of a critic claim whose run is of a step of another role = %q..%q, %v; want none, unread", base, head, err)
	}
}

// A role of type review the issue's plan defines, and the deployment does not, launches as the
// reviewer does on the head its record holds: a claim whose run works the critic's own step is
// given the head of that step's task pull request and that pull request's base, with its review
// environment and the commits prepared in the issue's workspace, while its launch keeps all the
// plan gives it: the plan's model, the plan's prompt, which carries a marker of the test's own into
// the composed prompt, and the mark of a role of the plan. A claim of the critic whose run, a
// reviewer agent's, works that agent's reviewer step is given no head and reads none. Once the
// critic's own run has ended and its task stands at its merge, the critic still follows the pull
// request of its run's task (record.Store.PullRequestRowOfRun), not the issue's: an ended run keeps
// the pull request it held, as TestAReviewerThatRunsNoStepReviewsTheTaskOfTheStepItRanLast holds.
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
	// setStep makes step 2 of task b a step of role whose stored agent is agent's, run by the claim
	// whose token ends in agent.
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
	builder := planCriticSpecs(t, config.Config{}, "capture", "CAPTURE-1", planwords.TypeReview, marker, w.reviewCommits, &prepared)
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

// reviewBasesServer is GitHub's REST API answering the read of each of prs, pull requests of
// acme/widgets, with its recorded head and base; any other read is not found.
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

// A review claim past its step still follows the issue's pull request in merging, and its
// launch reads the base for that same head.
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
	if _, head, gotBase, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, token, time.Time{}); err != nil || head != second || gotBase != base {
		t.Fatalf("the reviewer's commits in merging = %q..%q, %v; want %s..%s", gotBase, head, err, base, second)
	}
}

// seedMergingReviewer records a one-task plan whose reviewer's step has ended, its run ended under
// the reviewer's own claim, and whose task now stands at merging.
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

// A reviewer's launch reads its commits from the pull request its task's round judges, which an
// issue may open on any branch and link, not only from a pull request on the task's own branch.
// CAPTURE-1 links acme/widgets#9118, open on another issue's branch, and has no
// pull request on legion/CAPTURE-1, so the run of its one task's review names none. That task
// works the issue's links (workflow's worksLinks), so its reviewer launches at the linked pull
// request's head over the base tip GitHub answers for it, both while its review runs and before
// that run starts, and a send to it is fenced to that head. A launch stays refused where the
// linked pull request is closed, and for the reviewer of task b of a plan whose task a needs b:
// b does not merge, and its round judges its own pull request alone.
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
		// draftFirst links a draft pull request, #9117, before #9118: the launch reviews #9118.
		draftFirst bool
	}{
		{name: "the reviewer of the issue's one task", seed: seededAt(phase.Reviewing), linked: open, token: captureReviewClaim, reads: true},
		{name: "the reviewer before its first run", seed: seededAt(phase.Implementing), linked: open, token: captureReviewClaim, reads: true},
		{name: "a draft linked before it", seed: seededAt(phase.Reviewing), linked: open, token: captureReviewClaim, reads: true, draftFirst: true},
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
			links := []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 9118}}
			rows := []record.PullRequest{tc.linked}
			if tc.draftFirst {
				links = append([]record.PullRequestLink{{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 9117}}, links...)
				rows = append(rows, linkedPullRow("CAPTURE-1", "acme/widgets", 9117, "legion/DRAFT-1", strings.Repeat("d", 40)))
			}
			seedLinks(t, pool, "CAPTURE-1", links, rows...)
			if tc.draftFirst {
				at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
				if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.NewStore().SetPullRequestDraft(ctx, tx, "acme/widgets", 9117, true, at, at)
					return err
				}); err != nil {
					t.Fatalf("mark #9117 a draft: %v", err)
				}
			}
			w := readRuntime(pool, github, quietLogger())
			reviewed, head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, tc.token, time.Time{})
			fenced, fenceErr := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, tc.token)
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
// its head and base. Its preparation (outbox.ensureReviewObjects) fetches them into CAPTURE-1's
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

// seedAssignedReview records CAPTURE-1 and CAPTURE-2 on acme/widgets at generation 1, each standing
// in reviewing with its reviewer's run open (seedIssueAt), then runs each of writes, all in one
// transaction.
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
			if head, err := w.reviewHead(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim); err != nil || head != tc.head {
				t.Fatalf("the head that fences delivery to CAPTURE-1's reviewer = %q, %v; want %q", head, err, tc.head)
			}
			_, head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, captureReviewClaim, time.Time{})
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

// commitsBetweenReads is a record store that, once, after the launch read's read of the issue's
// merge pull request and before its read of the assignment, commits writes on another connection
// of pool.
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
