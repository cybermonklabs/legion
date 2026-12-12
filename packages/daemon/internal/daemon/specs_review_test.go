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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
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
		reviewCommits: func(_ context.Context, issue string, _ claim.Role, _ claim.Token) (string, string, error) {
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

	// Each review role the deployment defines launches as the reviewer does: the recorded commits
	// are read for it and prepared in the issue's workspace, and it is told them and their Git.
	s.hostWorkspaces = true
	cfg := config.Config{Roles: []config.Role{
		{Name: "security-reviewer", Type: planwords.TypeReview},
		{Name: "critic", Type: planwords.TypeReview},
	}}
	s.roleOf, s.roleCommits = cfg.RoleOf, roleCommits(cfg.Deployment(), nil)
	s.deployed = appauth.DeploymentApps{"security-reviewer": appauth.Review, "critic": appauth.Review}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		ensured, headsRead = nil, nil
		spec, err := launch(role)
		if err != nil {
			t.Fatalf("SpawnSpec of %s: %v", role, err)
		}
		if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review objects S1-2 acme/widgets " + base + ".." + head}; !slices.Equal(ensured, want) {
			t.Errorf("%s's launch ensured %q, want %q, as the reviewer's does", role, ensured, want)
		}
		if spec.ReviewHead != head || spec.ReviewBase != base || !slices.Equal(headsRead, []string{"S1-2"}) {
			t.Errorf("%s's spec names %s..%s after reading the heads of %q, want %s..%s read once for S1-2", role, spec.ReviewBase, spec.ReviewHead, headsRead, base, head)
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
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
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
			planRole := planRoleOn("S1-2", record.PlanRole{Role: "critic", Type: tc.planned, Model: "m-plan", Prompt: "# Critic\n\n" + marker})
			s := specs{
				stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
				roleOf: cfg.RoleOf, planRole: planRole, roleCommits: roleCommits(cfg.Deployment(), planRole),
				deployed: deploymentApps(cfg.Roles),
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
				},
				identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
					return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
				},
				hostWorkspaces: true,
				ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error {
					return nil
				},
				reviewCommits: func(_ context.Context, issue string, _ claim.Role, _ claim.Token) (string, string, error) {
					headsRead = append(headsRead, issue)
					return head, base, nil
				},
				prepareReview: func(_ context.Context, issue string, _ ghrepo.Repository, _, base, at string) error {
					ensured = append(ensured, issue+" "+base+".."+at)
					return nil
				},
				reviewGit: "/usr/bin/git",
			}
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
			if spec.PlanRole != tc.planRole {
				t.Errorf("the critic's spec says it is the plan's role: %t, want %t", spec.PlanRole, tc.planRole)
			}
			if !tc.planRole {
				if spec.Model != "m-deployed" {
					t.Errorf("the deployment's critic launches on the model %q, want m-deployed", spec.Model)
				}
				return
			}
			if spec.Model != "m-plan" {
				t.Errorf("the plan's critic launches on the model %q, want the plan's m-plan", spec.Model)
			}
			composed, err := runtime.ComposePrompt(spec.Prompt)
			if err != nil {
				t.Fatalf("compose the critic's launch prompt: %v", err)
			}
			if !strings.Contains(composed, marker) {
				t.Errorf("the plan's critic's launch prompt holds no marker %q of the plan's prompt", marker)
			}
		})
	}
}

// Delivery can read an empty head before an issue has a pull request.
// A repository reviewer cannot launch without that record.
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	reviewer := mustClaimToken(t, "CAPTURE-1", claim.RoleReviewer)
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1", claim.RoleReviewer, reviewer); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	if head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", claim.RoleReviewer, reviewer); err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
		t.Fatalf("review launch without a pull request = %q..%q, %v; want a refusal that is no wait", base, head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1", claim.RoleReviewer, reviewer); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}

// A review role, the reviewer or one the deployment defines, reviews the pull request of the task
// whose step its claim's agent runs as that role (record.Issue.StepOfClaimAgent), never another
// task's, whichever agent holds the role and whichever role's phases row is newer. A claim whose
// agent runs no step reviews the issue's pull request. The launch is given that head
// (specs.reviewCommits), and the base is read for that same pull request (readReviewBase), which
// refuses a recorded head that is no full commit ID by its number. A claim whose agent runs a step
// of another role reviews no head and reads no pull request.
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
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: role,
				Claim: reviewClaim(role, agent).Token, StepTask: "b", StepPlace: 2, Entry: 1})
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
		if err := records.MoveTask(ctx, tx, "CAPTURE-1", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer,
			Claim: reviewer.Token, StepTask: "a", StepPlace: 2, Entry: 2})
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.reviewHead(ctx, "CAPTURE-1", "critic", reviewClaim("critic", "critic").Token); err != nil || got != "task-head" {
		t.Fatalf("another role's newer row changed critic's head to %q, %v", got, err)
	}
	if got, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, reviewer.Token); err != nil || got != "issue-head" {
		t.Fatalf("the reviewer's new task reads %q, %v, want issue-head", got, err)
	}

	// Two claims of the same role keep their own heads, even when another agent's phases row is
	// newer. The launch's ReviewHead is the head its role-init prepares and its process reviews.
	setReviewStep(claim.RoleReviewer, "reviewer-2")
	second := reviewClaim(claim.RoleReviewer, "reviewer-2")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer,
			Claim: second.Token, StepTask: "b", StepPlace: 2, Entry: 3})
	}); err != nil {
		t.Fatal(err)
	}
	// The base is read for the head's own pull request: this record's heads are no full commit IDs,
	// so the read refuses before it asks GitHub, naming the task's pull request.
	if _, _, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, second.Token); err == nil || !strings.Contains(err.Error(), "pull request #87") {
		t.Fatalf("the second reviewer's launch commits = %v, want the base read of its task's pull request #87", err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Roles: []config.Role{{Name: "critic", Type: planwords.TypeReview}}}
	builder := specs{
		project: "capture", prompts: composer, appOwners: noAppOwners,
		reviewCommits: func(ctx context.Context, issue string, role claim.Role, token claim.Token) (string, string, error) {
			head, err := w.reviewHead(ctx, issue, role, token)
			return head, "", err
		},
		roleOf: cfg.RoleOf, roleCommits: roleCommits(cfg.Deployment(), nil),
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
		return records.MoveTask(ctx, tx, "CAPTURE-1", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	launchHead(reviewer, "issue-head")
	launchHead(second, "task-head")
	wrongRole := second
	wrongRole.Role = "critic"
	launchHead(wrongRole, "")
	if head, base, err := w.reviewCommits(ctx, "CAPTURE-1", "critic", second.Token); err != nil || head != "" || base != "" {
		t.Fatalf("launch commits of a critic claim whose agent runs a step of another role = %q..%q, %v; want none, unread", base, head, err)
	}
}

// A role of type review the issue's plan defines, and the deployment does not, launches as the
// reviewer does on the head its record holds: a claim whose agent runs the critic's own step is
// given the head of that step's task pull request and that pull request's base (S1), with its
// review environment and the commits prepared in the issue's workspace, while its launch keeps all
// the plan gives it: the plan's model, the plan's prompt, which carries a marker of the test's own
// into the composed prompt, and the mark of a role of the plan. The same claim whose agent runs a
// step of another role is given no head and reads none (S3), and once its agent runs no step it is
// given the issue's pull request's head (S2).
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
	token, err := claim.AgentToken("capture", "CAPTURE-1", "critic")
	if err != nil {
		t.Fatal(err)
	}
	critic := supervise.Claim{Token: token, Project: "capture", Tree: "CAPTURE-1", Issue: "CAPTURE-1", Role: "critic"}
	setStepRole := func(role claim.Role) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_steps set role = $1, agent = 'critic'
				where issue = 'CAPTURE-1' and generation = 1 and task = 'b' and position = 2`, string(role))
			if err != nil {
				return err
			}
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: role, Claim: token, StepTask: "b", StepPlace: 2, Entry: 1})
		}); err != nil {
			t.Fatal(err)
		}
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var prepared []string
	planRole := planRoleOn("CAPTURE-1", record.PlanRole{Role: "critic", Type: planwords.TypeReview, Model: "m-plan", Prompt: "# Critic\n\n" + marker})
	cfg := config.Config{}
	builder := specs{
		stateDir: t.TempDir(), project: "capture", prompts: composer, appOwners: noAppOwners,
		roleOf: cfg.RoleOf, planRole: planRole, roleCommits: roleCommits(cfg.Deployment(), planRole),
		reviewCommits: w.reviewCommits,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}, nil
		},
		hostWorkspaces:  true,
		ensureWorkspace: func(context.Context, string, ghrepo.Repository, string) error { return nil },
		prepareReview: func(_ context.Context, issue string, _ ghrepo.Repository, _, base, at string) error {
			prepared = append(prepared, issue+" "+base+".."+at)
			return nil
		},
		reviewGit: "/usr/bin/git",
	}
	launch := func(what, head, wantBase string) runtime.SpawnSpec {
		t.Helper()
		prepared = nil
		spec, err := builder.SpawnSpec(ctx, critic)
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
		if spec.Model != "m-plan" || !spec.PlanRole {
			t.Fatalf("%s: the plan's critic launches on the model %q as the plan's role %t, want m-plan as the plan's role", what, spec.Model, spec.PlanRole)
		}
		composed, err := runtime.ComposePrompt(spec.Prompt)
		if err != nil {
			t.Fatalf("%s: compose the plan's critic's launch prompt: %v", what, err)
		}
		if !strings.Contains(composed, marker) {
			t.Fatalf("%s: the plan's critic's launch prompt holds no marker %q of the plan's prompt", what, marker)
		}
		return spec
	}

	setStepRole("critic")
	spec := launch("S1, its own step", taskHead, base)
	if spec.Env[workspace.ReviewGitExecEnv] != "/usr/bin/git" {
		t.Errorf("the plan's critic is told %s=%q, want the Git that prepared its commits", workspace.ReviewGitExecEnv, spec.Env[workspace.ReviewGitExecEnv])
	}

	setStepRole(claim.RoleReviewer)
	launch("S3, a step of another role", "", "")

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, "CAPTURE-1", 1, "b", record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	launch("S2, no running step", issueHead, base)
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
	github := reviewCommitsServer(t, second, base)
	w := readRuntime(pool, github, quietLogger())
	if head, err := w.reviewHead(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != second {
		t.Fatalf("the reviewer's head in merging = %q, %v; want the issue's new head %s", head, err, second)
	}
	if head, gotBase, err := w.reviewCommits(ctx, "CAPTURE-1", claim.RoleReviewer, token); err != nil || head != second || gotBase != base {
		t.Fatalf("the reviewer's commits in merging = %q..%q, %v; want %s..%s", gotBase, head, err, base, second)
	}
}

func reviewCommitsServer(t *testing.T, head, base string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":86,"head":{"sha":%q},"base":{"sha":%q}}`, head, base)
	}})
}

// seedMergingReviewer records a one-task plan whose reviewer's step has ended and whose task now
// stands at merging, with the reviewer's own phases row kept for its claim.
func seedMergingReviewer(t *testing.T, pool *store.Pool, head string) claim.Token {
	t.Helper()
	seedTasks(t, pool, []string{"default"}, "default", openOn(86, "legion/CAPTURE-1", head))
	records := record.NewStore()
	ctx := context.Background()
	token := mustClaimToken(t, "CAPTURE-1", claim.RoleReviewer)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer,
			Claim: token, StepTask: "default", StepPlace: 2, Entry: 1}); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, "CAPTURE-1")
		if err != nil {
			return err
		}
		issue.Phase = phase.Merging
		if err := records.PutIssue(ctx, tx, *issue); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, issue.Key, issue.Generation, "default",
			record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("move the reviewer's task past its step into merging: %v", err)
	}
	return token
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
