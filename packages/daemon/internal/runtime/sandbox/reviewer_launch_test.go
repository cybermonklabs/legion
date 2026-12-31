package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestPodWorktreeCheckWaitsForUpdatedWorkerImage(t *testing.T) {
	t.Parallel()
	g, r, loc := recordedAt(t, "230", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219})
	r.image = nextImage
	g.launcher(otherToken)
	spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	spec.ReviewHead = strings.Repeat("a", 40)
	spec.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(spec.Issue, "check"), Revision: spec.ReviewHead}
	started, err := r.Spawn(g.ctx, spec)
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("worktree check got %+v, %v, want a wait for the update of pod %s", started, err, loc.Sandbox.PodUID)
	}
}

func TestAReviewersLaunchKeepsThePodUntilItsGeneralReplacement(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}
	for _, recorded := range []string{"225", "230"} {
		for _, oldImage := range []bool{false, true} {
			t.Run(fmt.Sprintf("contract %s, old image %t", recorded, oldImage), func(t *testing.T) {
				t.Parallel()
				g, r2, loc := recordedAt(t, recorded, contracts)
				if oldImage {
					r2.image = nextImage
				}
				g.launcher(otherToken)
				reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)

				started, err := r2.Spawn(g.ctx, reviewer)

				if err != nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("the reviewer's launch into a pod recorded at %s = %+v, %v; want it started in pod %s", recorded, started, err, loc.Sandbox.PodUID)
				}
			})
		}
	}
}

func TestAReviewOfA64DigitHeadWaitsForAPodMadeAtTheSHA256ReviewHeadsEntry(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 250, Floor: 230, FirstFloor: 219, SHA256ReviewHeads: 245}
	for _, tc := range []struct {
		recorded string
		digits   int
		waits    bool
	}{
		{recorded: "240", digits: 40},
		{recorded: "240", digits: 64, waits: true},
		{recorded: "245", digits: 40},
		{recorded: "245", digits: 64},
	} {
		t.Run(fmt.Sprintf("contract %s, %d-digit head", tc.recorded, tc.digits), func(t *testing.T) {
			t.Parallel()
			g, r2, loc := recordedAt(t, tc.recorded, contracts)
			g.launcher(otherToken)
			reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			reviewer.ReviewHead, reviewer.ReviewBase = strings.Repeat("a", tc.digits), strings.Repeat("b", tc.digits)

			started, err := r2.Spawn(g.ctx, reviewer)

			if !tc.waits {
				if err != nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("the reviewer's launch at a %d-digit head into a pod recorded at %s = %+v, %v; want it started in pod %s",
						tc.digits, tc.recorded, started, err, loc.Sandbox.PodUID)
				}
				return
			}
			var refusal *runtime.AwaitingPodRound
			if !errors.As(err, &refusal) || refusal.Pod.Sandbox == nil || refusal.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
				!strings.Contains(refusal.Reason, "SHA-256 repository's head") || !strings.Contains(refusal.Reason, "contract 245") ||
				!strings.Contains(refusal.Reason, "contract 240") {
				t.Fatalf("the reviewer's launch at a 64-digit head into a pod recorded at 240 = %+v, %v; want a wait for pod %s's round that names the SHA-256 repository's head and both contracts",
					started, err, loc.Sandbox.PodUID)
			}
		})
	}
}

func TestAPodRejectsOverridesOfItsReviewEvidenceInputs(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewBaseRefEnv, workspace.ReviewCheckoutOnlyEnv, workspace.ReviewGitExecEnv, "LEGION_REVIEW_COMPARISON", "LEGION_TASK_WORKTREE"} {
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Env[name] = "x"
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+name) {
			t.Errorf("prepare of a reviewer's spec that sets %s = %v, want a refusal naming it", name, err)
		}
	}
}

func TestAPodKeepsPublishedGitEnvironmentNamesReserved(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_KEY_9", "GIT_CONFIG_VALUE_9", "GIT_CONFIG_KEY_10", "GIT_CONFIG_VALUE_10",
		"GIT_CONFIG_KEY_11", "GIT_CONFIG_VALUE_11", "GIT_CONFIG_KEY_12", "GIT_CONFIG_VALUE_12",
	} {
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Env[name] = "x"
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+name) {
			t.Errorf("prepare with %s = %v, want the reserved-name refusal", name, err)
		}
		if err := CheckPod(Pod{Env: map[string]string{name: "x"}}, claim.Roles, nil, testOptions().Tools, nil, nil, postgresStore, NoExchange, false); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("CheckPod with %s = %v, want the reserved-name refusal", name, err)
		}
		if err := CheckPod(Pod{}, claim.Roles, map[string]string{name: "git-setting"}, testOptions().Tools, nil, nil, postgresStore, NoExchange, false); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("CheckPod with provider key %s = %v, want the reserved-name refusal", name, err)
		}
	}
}

func TestAPodReviewerIsToldTheIssueWorkspaceItsRecordedCommitsAndItsGit(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	environment := func(spec runtime.SpawnSpec) map[string]string {
		t.Helper()
		env := map[string]string{}
		for _, entry := range r.mainEnvironment(launchOf(t, r, spec)) {
			env[entry.Name] = entry.Value
		}
		return env
	}
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.ReviewHead, reviewer.ReviewBase = head, base
	reviewer.ReviewBaseRef = "release"
	const evidence = `{"repository":"acme/review","repository_id":47,"pull_request":9,"state":"unavailable"}`
	reviewer.ReviewComparison = evidence
	located, err := workspace.Location(TreeRoot, reviewer.Repository, reviewer.Issue)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"LEGION_WORKSPACE": located.Dir, workspace.ReviewHeadEnv: head, workspace.ReviewBaseEnv: base,
		workspace.ReviewBaseRefEnv: "release",
		"LEGION_REVIEW_COMPARISON": evidence,
		"GIT_CONFIG_COUNT":         strconv.Itoa(len(gitConfigPairs)),
	}
	for i, pair := range gitConfigPairs {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)], want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = pair[0], pair[1]
	}
	env := environment(reviewer)
	for name, value := range want {
		if env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, env[name], value)
		}
	}
	for _, name := range []string{workspace.ReviewGitExecEnv, "LEGION_DEFAULT_BRANCH", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		if value, told := env[name]; told {
			t.Errorf("the reviewer's launch tells it %s=%q, which no runtime sets", name, value)
		}
	}
	for name := range env {
		if strings.HasPrefix(name, "GIT_CONFIG_") {
			if _, shared := want[name]; !shared {
				t.Errorf("the reviewer is told extra Git configuration %s=%q", name, env[name])
			}
		}
	}
	reviewer.ReviewHead, reviewer.ReviewBase = "", ""
	for name, value := range environment(reviewer) {
		if name == workspace.ReviewHeadEnv || name == workspace.ReviewBaseEnv || name == workspace.ReviewBaseRefEnv || name == "LEGION_REVIEW_COMPARISON" {
			t.Errorf("a reviewer given no head is told %s=%q", name, value)
		}
	}

	tester := workerSpec(t)
	tester.ReviewHead, tester.ReviewBase = head, base
	tester.ReviewCheckoutOnly = true
	env = environment(tester)
	if env["LEGION_WORKSPACE"] != located.Dir {
		t.Errorf("the tester's LEGION_WORKSPACE = %q, want the issue's workspace %s", env["LEGION_WORKSPACE"], located.Dir)
	}
	if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(gitConfigPairs)) {
		t.Errorf("the tester's GIT_CONFIG_COUNT = %q, want the %d pairs every role's git reads", env["GIT_CONFIG_COUNT"], len(gitConfigPairs))
	}
	if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != base {
		t.Errorf("the tester's checkout = %q..%q, want %s..%s", env[workspace.ReviewBaseEnv], env[workspace.ReviewHeadEnv], base, head)
	}
	if env[workspace.ReviewCheckoutOnlyEnv] != "1" {
		t.Errorf("sandbox tester has no checkout-only marker: %q", env[workspace.ReviewCheckoutOnlyEnv])
	}
	for _, name := range []string{workspace.ReviewGitExecEnv, "LEGION_DEFAULT_BRANCH", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		if value, told := env[name]; told {
			t.Errorf("the tester is told unexpected %s=%q", name, value)
		}
	}
}

func TestPodWorktreeCheckStartsAtConfirmedRevision(t *testing.T) {
	// Not parallel: role-init changes the process environment and current directory.
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	spec.Repository = ghrepo.MustParse("acme/widgets")
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(spec.Issue), strings.ToLower(spec.Issue))
	git := fixturegit.CompiledGit(t)
	head := func(dir string) string { return layout.Do(dir, git, "rev-parse", "HEAD") }
	issueHead := head(layout.Issue)
	joined := layout.Commit("", map[string]string{"base.txt": "joined\n"}, "joined inputs")
	layout.Do(layout.Clone, git, "fetch", layout.Seed, joined)
	if joined == issueHead {
		t.Fatal("the joined and issue commits must differ")
	}
	writeFile(t, filepath.Join(layout.Issue, "base.txt"), "tracked edit\n")
	writeFile(t, filepath.Join(layout.Issue, "local"), "untracked edit\n")
	status := layout.Do(layout.Issue, git, "status", "--porcelain=v2", "--branch")
	next := layout.Commit("", map[string]string{"base.txt": "next\n"}, "updated join")
	layout.Do(layout.Clone, git, "fetch", layout.Seed, next)
	t.Chdir(layout.Root)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(workspace.ReviewGitExecEnv, "")
	startCheck := func(revision, body string) string {
		t.Helper()
		spec.TaskWorktree = &runtime.TaskWorktree{Name: workspace.NativeTaskWorktree(spec.Issue, "check"), Revision: revision}
		spec.ReviewHead = revision
		start := launcherCommand(launchOf(t, r, spec), r)
		for _, pair := range start.Env {
			name, value, _ := strings.Cut(pair, "=")
			switch name {
			case "LEGION_WORKSPACE":
				value = filepath.Join(layout.Root, "state", strings.TrimPrefix(value, TreeRoot))
			case "PATH":
				value = filepath.Dir(git) + ":" + filepath.Dir(layout.JJ) + ":" + value
			case "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME":
				value = filepath.Join(layout.Root, name)
			case "TMPDIR":
				value = layout.Root
			}
			t.Setenv(name, value)
		}
		if err := launcher.EnterRoleWorkspace(t.Context(), os.Getenv("LEGION_WORKSPACE"), nil); err != nil {
			t.Fatal(err)
		}
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if got := head(dir); got != revision || dir == layout.Issue {
			t.Fatalf("role-init started the check in %s at %s, want a separate checkout of %s (issue HEAD %s)", dir, got, revision, issueHead)
		}
		if err := fileHolds(filepath.Join(dir, "base.txt"), body); err != nil {
			t.Error(err)
		}
		if got := os.Getenv("LEGION_WORKSPACE"); got != layout.Issue {
			t.Errorf("LEGION_WORKSPACE = %s, want the issue directory %s", got, layout.Issue)
		}
		return dir
	}
	first := startCheck(joined, "joined\n")
	writeFile(t, filepath.Join(first, "base.txt"), "prior check edit\n")
	writeFile(t, filepath.Join(first, "scratch"), "prior check output\n")
	spec.Generation++
	spec.ReviewBase, spec.ReviewCheckoutOnly = issueHead, true
	startCheck(next, "next\n")
	if head(first) != joined {
		t.Error("the next check moved the earlier check's HEAD")
	}
	for name, body := range map[string]string{"base.txt": "prior check edit\n", "scratch": "prior check output\n"} {
		if err := fileHolds(filepath.Join(first, name), body); err != nil {
			t.Error(err)
		}
	}
	if head(layout.Issue) != issueHead || layout.Do(layout.Issue, git, "status", "--porcelain=v2", "--branch") != status {
		t.Error("the check changed the issue's HEAD or edits")
	}
	for name, body := range map[string]string{"base.txt": "tracked edit\n", "local": "untracked edit\n"} {
		if err := fileHolds(filepath.Join(layout.Issue, name), body); err != nil {
			t.Error(err)
		}
	}
}

func TestAReviewersRelaunchInItsPodIsToldTheNewHead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	reviewer.ReviewHead = "1111111111111111111111111111111111111111"
	loc := g.spawn(reviewer)
	if got := startEnv(lastStart(t, g, otherToken))[workspace.ReviewHeadEnv]; got != reviewer.ReviewHead {
		t.Fatalf("the reviewer's first generation was told %s=%q, want %s", workspace.ReviewHeadEnv, got, reviewer.ReviewHead)
	}

	const moved = "2222222222222222222222222222222222222222"
	reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile, reviewer.ReviewHead = 2, "boot-reviewer-g2", resumeSession, moved
	relaunched, err := g.r.Resume(g.ctx, &loc, reviewer)
	if err != nil {
		t.Fatalf("Resume the reviewer at the moved head: %v", err)
	}
	if relaunched.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the reviewer's relaunch moved it from pod %s to %s, want its pod kept", loc.Sandbox.PodUID, relaunched.Sandbox.PodUID)
	}
	start := lastStart(t, g, otherToken)
	if got := startEnv(start)[workspace.ReviewHeadEnv]; start.Generation != 2 || got != moved {
		t.Fatalf("the reviewer's generation %d was told %s=%q, want generation 2 told %s", start.Generation, workspace.ReviewHeadEnv, got, moved)
	}
}

func TestAPodLaunchCarriesTheSuppliedCommitsForAnyRole(t *testing.T) {
	t.Parallel()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	options := goldenOptions()
	withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(nil, &options)
	r, err := configure(options)
	if err != nil {
		t.Fatal(err)
	}
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleTester, claim.RoleImplementer} {
		token, err := claim.NewToken(testProject, testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		spec := testSpec(t, token, role, testTree)
		spec.ReviewHead, spec.ReviewBase = head, base
		spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, nil)}
		const comparison = `{"repository":"acme/review","repository_id":47,"pull_request":9,"state":"unavailable"}`
		spec.ReviewComparison = comparison
		env := map[string]string{}
		for _, entry := range r.mainEnvironment(launchOf(t, r, spec)) {
			env[entry.Name] = entry.Value
		}
		shared, err := WorkspaceDir(spec.Repository, spec.Issue)
		if err != nil || env["LEGION_WORKSPACE"] != shared {
			t.Fatalf("%s's workspace = %s, %v, want the issue's workspace %s", role, env["LEGION_WORKSPACE"], err, shared)
		}
		if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != base {
			t.Errorf("%s's checkout = %q..%q, want %s..%s", role, env[workspace.ReviewBaseEnv], env[workspace.ReviewHeadEnv], base, head)
		}
		if value, told := env[workspace.ReviewGitExecEnv]; told {
			t.Errorf("%s is told %s=%q before role-init", role, workspace.ReviewGitExecEnv, value)
		}
		if got := env[workspace.ReviewComparisonEnv]; role == claim.RoleReviewer && got != comparison || role != claim.RoleReviewer && got != "" {
			t.Errorf("%s got comparison %q for its recorded checkout", role, got)
		}
		if role != claim.RoleReviewer {
			spec.ReviewTask = new(false)
			spec.ReviewBase = ""
			env := startEnv(launcherCommand(launchOf(t, r, spec), r))
			if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != "" || env[workspace.ReviewComparisonEnv] != "" {
				t.Errorf("the native %s without an exact base lost its selected checkout or received review proof", role)
			}
		}
	}
}

func planRolesOf(roles ...plan.PlanRole) func(context.Context, string, claim.Role) (plan.PlanRole, bool, error) {
	return func(_ context.Context, issue string, role claim.Role) (plan.PlanRole, bool, error) {
		for _, defined := range roles {
			if issue == testTree && defined.Name == string(role) {
				return defined, true, nil
			}
		}
		return plan.PlanRole{}, false, nil
	}
}

func plannedApps(roles ...plan.PlanRole) func(context.Context, string, claim.Role) (appauth.Planned, error) {
	read := planRolesOf(roles...)
	return func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		defined, found, err := read(ctx, issue, role)
		return appauth.Planned{Defines: found, Type: defined.Type}, err
	}
}

func TestPlanRolesReceiveTheirSuppliedCommits(t *testing.T) {
	t.Parallel()
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name    string
		planned plan.Type
	}{
		{name: "a role of type review of the plan", planned: plan.TypeReview},
		{name: "a role of type testing of the plan", planned: plan.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			critic := plan.PlanRole{Name: "critic", Type: tc.planned}
			g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(critic)))
			g.store.plan(testTree, map[claim.Agent]claim.Role{"critic": "critic"})
			token, err := claim.NewToken(testProject, testTree, "critic")
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, token, "critic", testTree)
			spec.PlanRole, spec.ReviewHead, spec.ReviewBase = true, head, base
			spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase("critic", &critic)}
			g.spawn(spec)
			env := startEnv(lastStart(t, g, token))
			if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != base {
				t.Errorf("the critic's checkout = %q..%q, want %s..%s", env[workspace.ReviewBaseEnv], env[workspace.ReviewHeadEnv], base, head)
			}
			if value, told := env[workspace.ReviewGitExecEnv]; told {
				t.Errorf("the critic is told %s=%q before role-init", workspace.ReviewGitExecEnv, value)
			}
		})
	}
}

func TestAPlanReviewRoleWaitsForTheReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 250, Floor: 230, FirstFloor: 219, ReviewRoles: 245}
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	critic, prober := plan.PlanRole{Name: "critic", Type: plan.TypeReview}, plan.PlanRole{Name: "prober", Type: plan.TypeTesting}
	planned := map[claim.Role]plan.PlanRole{"critic": critic, "prober": prober}
	options := func(o *Options) {
		o.Contracts = contracts
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(critic, prober))(nil, o)
	}
	g := newRig(t, nil, withOptions(options))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"critic": "critic", "prober": "prober"})
	loc := g.spawn(workerSpec(t))
	r := restartedOver(t, g, loc, options)
	holdContract(t, g, r, loc.Sandbox.Name, "240")
	specOf := func(role claim.Role) runtime.SpawnSpec {
		token, err := claim.NewToken(testProject, testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		spec := testSpec(t, token, role, testTree)
		defined := planned[role]
		spec.PlanRole, spec.PhaseCommits = true, runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, &defined)}
		return spec
	}
	start := func(role claim.Role) (runtime.Locator, error) {
		spec := specOf(role)
		g.launcher(spec.Claim)
		return r.Spawn(g.ctx, spec)
	}
	_, err := start("critic")
	var wait *runtime.AwaitingPodRound
	const reason = "review role critic needs a pod whose role-init prepares its recorded review commits (contract 245), and its pod was made at contract 240"
	if !errors.As(err, &wait) || !strings.Contains(err.Error(), reason) {
		t.Fatalf("the plan's critic's start at contract 240 = %v, want a capability wait saying %q", err, reason)
	}
	pod, gap, lacks := r.PodLacksReviewCommits(testTree, "critic")
	if !lacks || pod != loc.Sandbox.PodUID || gap.Text != reason {
		t.Fatalf("the targeted read for the plan's critic = %s, %+v, %t, want the kept pod %s and the reason %q", pod, gap, lacks, loc.Sandbox.PodUID, reason)
	}
	probing, err := start("prober")
	if err != nil {
		t.Fatalf("the plan's prober of type testing started = %v, want it started in the kept pod", err)
	}
	_, proberGap, proberLacks := r.PodLacksReviewCommits(testTree, "prober")
	if !proberLacks || proberGap.Text == "" {
		t.Fatalf("the targeted read for the prober = %+v, %t, want the rule's reason, so the drift's check can fail", proberGap, proberLacks)
	}
	noReviewReason := func(what string, drift runtime.DriftReasons, err error) {
		t.Helper()
		if err != nil || slices.ContainsFunc(drift, func(d runtime.DriftReason) bool { return d.Text == gap.Text || d.Text == proberGap.Text }) {
			t.Errorf("%s = %+v, %v, want no error and neither of the reasons %q and %q", what, drift, err, gap.Text, proberGap.Text)
		}
	}
	drift, err := r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{"critic", "prober"})
	noReviewReason("the pod's drift read by the issue for the plan's critic and prober", drift, err)
	drift, err = r.PodDrift(g.ctx, runtime.Known{Claim: probing.Claim, Locator: &probing})
	noReviewReason("the prober's drift", drift, err)

	s, err := r.storedSandbox(loc.Sandbox.Name)
	if err != nil || s == nil {
		t.Fatalf("the stored Sandbox of %s = %v, %v; want it read", loc.Sandbox.Name, s, err)
	}
	for _, ordinary := range []claim.Role{claim.RoleReviewer, claim.RoleTester, claim.RoleImplementer} {
		control := launchOf(t, r, testSpec(t, otherToken, ordinary, testTree))
		if err := r.reviewRoleAwaitsCommits(control, s, g.pod(loc.Sandbox.Name)); err != nil {
			t.Errorf("%s above the unchanged floor waited: %v", ordinary, err)
		}
	}
	r.contracts.ReviewRoles = 240
	if started, err := r.Spawn(g.ctx, specOf("critic")); err != nil || started.Sandbox == nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the plan's critic at the capability did not start in the kept pod: %+v, %v", started, err)
	}
}

func TestAReviewRolesRecordedCommitsCountInItsStartFrame(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	token, err := claim.NewToken(testProject, testTree, "critic")
	if err != nil {
		t.Fatal(err)
	}
	writer := testSpec(t, token, "critic", testTree)
	writer.PlanRole = true
	writer.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: true}
	small, err := r.prepare(writer)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.FrameLen(launcherCommand(small, r))
	if err != nil {
		t.Fatal(err)
	}
	writer.Prompt.Addressing += strings.Repeat("x", shimwire.MaxFrameBytes-frame)
	if _, err := r.prepare(writer); err != nil {
		t.Fatalf("prepare of the critic that commits in its phase, its start frame %d bytes: %v, want it launched", shimwire.MaxFrameBytes, err)
	}
	reviewer := writer
	reviewer.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: false}
	reviewer.ReviewHead, reviewer.ReviewBase = head, base
	reviewer.ReviewComparison = `{"repository":"acme/review","repository_id":47,"pull_request":9,"state":"unavailable"}`
	_, err = r.prepare(reviewer)
	var refused *runtime.PromptTooLarge
	if !errors.As(err, &refused) || refused.Frame <= shimwire.MaxFrameBytes {
		t.Fatalf("prepare of the critic of type review with the same prompt: %v, want a PromptTooLarge whose frame counts its recorded commits", err)
	}
}

func TestALaunchWhoseSpecCarriesNoCommitAnswerIsRefused(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	for _, spec := range []runtime.SpawnSpec{workerSpec(t), testSpec(t, otherToken, claim.RoleReviewer, testTree), controllerSpec(t)} {
		unanswered := spec
		unanswered.PhaseCommits = runtime.PhaseCommits{}
		want := "the spec does not say whether " + string(spec.Role) + " commits in its phase"
		if _, err := g.r.prepare(unanswered); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("prepare of the %s's spec with no answer = %v, want a refusal saying %q", spec.Role, err, want)
		}
		if _, err := g.r.prepare(spec); err != nil {
			t.Errorf("prepare of the %s's spec with its machine's answer = %v, want it prepared", spec.Role, err)
		}
	}
	tester := workerSpec(t)
	unanswered := tester
	unanswered.PhaseCommits = runtime.PhaseCommits{}
	g.clearActions()
	bounded, cancel := context.WithTimeout(g.ctx, 5*time.Second)
	_, err := g.r.Spawn(bounded, unanswered)
	cancel()
	if err == nil || !strings.Contains(err.Error(), "the spec does not say whether tester commits in its phase") {
		t.Fatalf("the tester's Spawn with no answer = %v, want it refused for the missing answer", err)
	}
	if requests := g.requests(); len(requests) != 0 {
		t.Fatalf("the tester's refused Spawn made the requests %v, want none", requests)
	}
	g.spawn(tester)
	if len(g.requests()) == 0 {
		t.Fatal("the tester's Spawn with its machine's answer made no request, so the check above could not have seen one")
	}
}
