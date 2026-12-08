package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Under a runtime that leaves workspaces to the daemon's host (tmux), a reviewer's launch makes
// sure of the issue's workspace and then of the reviewer's own clone (ensureReviewClone) at the
// head of the issue's pull request the daemon records (reviewHead), and is told its git
// (workspace/reviewgit.go): the shim InstallReviewGit writes first on its PATH, no global or
// system configuration, and the pod's own git pairs followed by the fsmonitor off, the hooks at
// /dev/null, gc.auto=0 and maintenance.auto=false (workspace.ReviewGitConfig), after the role's git
// identity. Another role's launch is told none of it, makes no review clone and reads no head; a
// launch whose head cannot be read or whose review clone cannot be made is refused, naming the
// claim; and under a runtime that provisions its own (a Sandbox pod), which refuses PATH and the
// GIT_CONFIG names in a spec, nothing of it is asked of the host or told the spec but the head,
// which the spec carries to the pod's reviewer (runtime.SpawnSpec.ReviewHead).
func TestAHostReviewerWorksInACloneOfItsOwnWithItsOwnGit(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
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
		identity:       func(context.Context, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) { return bot, nil },
		hostWorkspaces: true,
		ensureWorkspace: func(_ context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
			ensured = append(ensured, "workspace "+issue+" "+repo.String()+"@"+defaultBranch)
			return nil
		},
		reviewHead: func(_ context.Context, issue string, _ claim.Role, _ claim.Token) (string, error) {
			headsRead = append(headsRead, issue)
			return head, refuseHead
		},
		ensureReviewClone: func(_ context.Context, issue string, repo ghrepo.Repository, _ claim.Role, defaultBranch, at string) error {
			ensured = append(ensured, "review clone "+issue+" "+repo.String()+"@"+defaultBranch+" at "+at)
			return refuse
		},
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
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review clone S1-2 acme/widgets@release/v7.1 at " + head}; !slices.Equal(ensured, want) {
		t.Errorf("the reviewer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != head || !slices.Equal(headsRead, []string{"S1-2"}) {
		t.Errorf("the reviewer's spec names head %q after reading the heads of %q, want %s read once for S1-2", spec.ReviewHead, headsRead, head)
	}
	bin := filepath.Join(workspace.ReviewGitDir(state), "bin")
	if first := strings.Split(spec.Env["PATH"], ":")[0]; first != bin {
		t.Errorf("the reviewer's PATH starts %q, want the shim's directory %s", first, bin)
	}
	if info, err := os.Stat(filepath.Join(bin, "git")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the reviewer's git shim at %s is no executable file: %v", filepath.Join(bin, "git"), err)
	}
	pairs := slices.Concat(sandbox.GitConfigPairs(), workspace.ReviewGitConfig())
	want := map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": strconv.Itoa(len(pairs))}
	for i, pair := range pairs {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)], want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = pair[0], pair[1]
	}
	for name, value := range bot.Env() {
		want[name] = value
	}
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
			t.Errorf("the implementer is told %s, which is the reviewer's alone", name)
		}
	}

	refuse = errors.New("the shared clone records no branch")
	reviewer, err := claim.NewToken("s1", "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launch(claim.RoleReviewer); err == nil || !strings.Contains(err.Error(), "the review clone of "+string(reviewer)) || !strings.Contains(err.Error(), "records no branch") {
		t.Errorf("SpawnSpec with a review clone that failed = %v, want the refusal naming the claim", err)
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
	if spec.ReviewHead != head {
		t.Errorf("a pod reviewer's spec names head %q, want %s, which its role-init checks its own clone out at", spec.ReviewHead, head)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("a pod reviewer's spec carries %s, which the Sandbox runtime sets itself", name)
		}
	}
	s.hostWorkspaces = true
	cfg := config.Config{Roles: []config.Role{
		{Name: "security-reviewer", Type: planwords.TypeReview},
		{Name: "critic", Type: planwords.TypeReview},
	}}
	s.roleOf, s.reviewsInOwnClone = cfg.RoleOf, cfg.Deployment().ReviewsInOwnClone
	s.deployed = appauth.DeploymentApps{"security-reviewer": appauth.Review, "critic": appauth.Review}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		ensured, headsRead = nil, nil
		var cloned claim.Role
		s.ensureReviewClone = func(_ context.Context, _ string, _ ghrepo.Repository, own claim.Role, _, at string) error {
			cloned = own
			if at != head {
				t.Errorf("%s's clone was provisioned at %s, want %s", own, at, head)
			}
			return nil
		}
		spec, err := launch(role)
		if err != nil || cloned != role || spec.ReviewHead != head || !slices.Equal(headsRead, []string{"S1-2"}) ||
			spec.Env["GIT_CONFIG_GLOBAL"] != "/dev/null" || !strings.HasPrefix(spec.Env["PATH"], bin+":") {
			t.Fatalf("%s's spec = %+v, clone role %s, heads %v, error %v", role, spec, cloned, headsRead, err)
		}
	}
}

// A reviewer's head is the head of its issue's pull request as the store records it at the
// launch (record.PullRequest's HeadSHA), and none for an issue the store records no pull request
// of, whose reviewer stands on the branch its shared clone records.
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	reviewer := mustClaimToken(t, "CAPTURE-1", claim.RoleReviewer)
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1", claim.RoleReviewer, reviewer); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1", claim.RoleReviewer, reviewer); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}

func TestAReviewCloneUsesItsRolesTaskPullRequestHead(t *testing.T) {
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

	// Two claims of the same role keep their own heads, even when another agent's phases row
	// is newer. Read the launch's ReviewHead, which the pod uses to provision its clone.
	setReviewStep(claim.RoleReviewer, "reviewer-2")
	second := reviewClaim(claim.RoleReviewer, "reviewer-2")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer,
			Claim: second.Token, StepTask: "b", StepPlace: 2, Entry: 3})
	}); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Roles: []config.Role{{Name: "critic", Type: planwords.TypeReview}}}
	builder := specs{
		project: "capture", prompts: composer, appOwners: noAppOwners, reviewHead: w.reviewHead,
		roleOf: cfg.RoleOf, reviewsInOwnClone: cfg.Deployment().ReviewsInOwnClone,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
	}
	launchHead := func(c supervise.Claim, want string) {
		t.Helper()
		spec, err := builder.SpawnSpec(ctx, c)
		if err != nil || spec.ReviewHead != want {
			t.Fatalf("%s's launch head = %q, %v; want %q from its own running step", c.Token, spec.ReviewHead, err, want)
		}
	}
	launchHead(reviewer, "issue-head")
	launchHead(second, "task-head")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, "CAPTURE-1", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	launchHead(reviewer, "")
	launchHead(second, "task-head")
	wrongRole := second
	wrongRole.Role = "critic"
	launchHead(wrongRole, "")
}
