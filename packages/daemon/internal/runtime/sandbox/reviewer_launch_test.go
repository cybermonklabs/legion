package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Reviewers launch in a kept pod as other roles do, below or at the contract floor and on either
// image. Floor drift still schedules replacement; it does not add a reviewer-only launch wait.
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

func TestAPodRejectsOverridesOfItsReviewEvidenceInputs(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewRepositoryEnv, workspace.ReviewGitExecEnv} {
		spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
		spec.Env[name] = "x"
		if _, err := r.prepare(spec); err == nil || !strings.Contains(err.Error(), "Env sets "+name) {
			t.Errorf("prepare of a reviewer's spec that sets %s = %v, want a refusal naming it", name, err)
		}
	}
}

// The published Git environment names remain unavailable to operator configuration, provider
// keys and launch specs even though ordinary reviewer launches no longer emit them.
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
		if err := CheckPod(Pod{Env: map[string]string{name: "x"}}, claim.Roles, nil, testOptions().Tools, nil, nil, postgresStore, NoExchange); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("CheckPod with %s = %v, want the reserved-name refusal", name, err)
		}
		if err := CheckPod(Pod{}, claim.Roles, map[string]string{name: "git-setting"}, testOptions().Tools, nil, nil, postgresStore, NoExchange); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("CheckPod with provider key %s = %v, want the reserved-name refusal", name, err)
		}
	}
}

// A pod's reviewer is told the issue's workspace as every role is, the pull request's head and
// base the daemon recorded and the repository of that pull request, which its role-init fetches
// them from (workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewRepositoryEnv, from
// the spec's ReviewHead, ReviewBase and ReviewRepository), and the same shared Git configuration
// as every other role. Its role-init, not the runtime, tells it workspace.ReviewGitExecEnv, and
// nothing tells it LEGION_DEFAULT_BRANCH. A reviewer given no head is told none of the three. A
// tester given a head, a base and a repository is told none of the reviewer's variables.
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
	reviewer.ReviewHead, reviewer.ReviewBase, reviewer.ReviewRepository = head, base, ghrepo.MustParse("partner/deploy")
	located, err := workspace.Location(TreeRoot, reviewer.Repository, reviewer.Issue)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"LEGION_WORKSPACE": located.Dir, workspace.ReviewHeadEnv: head, workspace.ReviewBaseEnv: base, workspace.ReviewRepositoryEnv: "partner/deploy",
		"GIT_CONFIG_COUNT": strconv.Itoa(len(gitConfigPairs)),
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
		if name == workspace.ReviewHeadEnv || name == workspace.ReviewBaseEnv || name == workspace.ReviewRepositoryEnv {
			t.Errorf("a reviewer given no head is told %s=%q", name, value)
		}
	}

	tester := workerSpec(t)
	tester.ReviewHead, tester.ReviewBase, tester.ReviewRepository = head, base, ghrepo.MustParse("partner/deploy")
	env = environment(tester)
	if env["LEGION_WORKSPACE"] != located.Dir {
		t.Errorf("the tester's LEGION_WORKSPACE = %q, want the issue's workspace %s", env["LEGION_WORKSPACE"], located.Dir)
	}
	if env["GIT_CONFIG_COUNT"] != strconv.Itoa(len(gitConfigPairs)) {
		t.Errorf("the tester's GIT_CONFIG_COUNT = %q, want the %d pairs every role's git reads", env["GIT_CONFIG_COUNT"], len(gitConfigPairs))
	}
	for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewRepositoryEnv, workspace.ReviewGitExecEnv, "LEGION_DEFAULT_BRANCH", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		if value, told := env[name]; told {
			t.Errorf("the tester is told unexpected %s=%q", name, value)
		}
	}
}

// TestAReviewersRelaunchInItsPodIsToldTheNewHead keeps the issue pod but sends the
// new generation the new head. The first generation's head is not carried on.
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

// Each review role the deployment defines is told what a pod's reviewer is told: the issue's
// workspace, as every role is, and the recorded head and base of its launch, by which its role-init
// prepares them, by the answer its machine gives the launch of whether the role commits in its
// phase (runtime.SpawnSpec.PhaseCommits, launch.reviewRole). Every other role is told the workspace
// and none of the review variables, though its spec carries a head and a base.
func TestDeploymentReviewRolesAreToldTheirRecordedCommits(t *testing.T) {
	t.Parallel()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	for _, role := range []string{"security-reviewer", "critic"} {
		deployment.Roles[role] = plan.RoleDef{Name: role, Type: plan.TypeReview}
	}
	options := goldenOptions()
	options.RoleApps.Deployed = appauth.DeploymentApps{"security-reviewer": appauth.Review, "critic": appauth.Review}
	withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(nil, &options)
	r, err := configure(options)
	if err != nil {
		t.Fatal(err)
	}
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic", claim.RoleTester, claim.RoleImplementer} {
		token, err := claim.NewToken(testProject, testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		spec := testSpec(t, token, role, testTree)
		spec.ReviewHead, spec.ReviewBase = head, base
		spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, nil)}
		env := map[string]string{}
		for _, entry := range r.mainEnvironment(launchOf(t, r, spec)) {
			env[entry.Name] = entry.Value
		}
		shared, err := WorkspaceDir(spec.Repository, spec.Issue)
		if err != nil || env["LEGION_WORKSPACE"] != shared {
			t.Fatalf("%s's workspace = %s, %v, want the issue's workspace %s", role, env["LEGION_WORKSPACE"], err, shared)
		}
		if deployment.ReviewsRecordedHead(role, nil) {
			if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != base {
				t.Errorf("%s is told %s=%q and %s=%q, want the recorded head %s and base %s, as the reviewer is",
					role, workspace.ReviewHeadEnv, env[workspace.ReviewHeadEnv], workspace.ReviewBaseEnv, env[workspace.ReviewBaseEnv], head, base)
			}
			continue
		}
		for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewRepositoryEnv, workspace.ReviewGitExecEnv} {
			if value, told := env[name]; told {
				t.Errorf("%s is told %s=%q, which a review role alone is told", role, name, value)
			}
		}
	}
}

// A review role the deployment defines starts only in a pod whose role-init prepares its recorded
// review commits (Contracts.ReviewRoles): a launch that keeps a pod recorded below that capability
// is refused with the rule's one reason, naming the pod's contract, which the targeted read
// (PodLacksReviewCommits) gives too. The pod's drift judges no role and gives no such reason:
// the daemon's sweep gives it, by the claim's role (internal/daemon's groupDrift), and its round
// replaces the pod. The built-in reviewer and every other role start in that same pod, which
// stands above the general floor, and the review role starts in the kept pod once the capability
// covers it.
func TestCustomReviewStartsWaitForTheReviewCommitsCapabilityOnly(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 250, Floor: 230, FirstFloor: 219, ReviewRoles: 245}
	for _, role := range []claim.Role{"security-reviewer", "critic"} {
		t.Run(string(role), func(t *testing.T) {
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			deployment.Roles["security-reviewer"] = plan.RoleDef{Name: "security-reviewer", Type: plan.TypeReview}
			deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: plan.TypeReview}
			options := func(o *Options) {
				o.Contracts = contracts
				o.RoleApps.Deployed = appauth.DeploymentApps{"security-reviewer": appauth.Review, "critic": appauth.Review}
				withProjectTokens(refusingOwnerTokens{refuse: new(atomic.Bool)})(nil, o)
			}
			g := newRig(t, nil, withOptions(options))
			loc := g.spawn(workerSpec(t))
			r := restartedOver(t, g, loc, options)
			holdContract(t, g, r, loc.Sandbox.Name, "240")
			token, err := claim.NewToken(testProject, testTree, role)
			if err != nil {
				t.Fatal(err)
			}
			g.launcher(token)
			spec := testSpec(t, token, role, testTree)
			spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, nil)}
			l := launchOf(t, r, spec)
			s, err := r.storedSandbox(loc.Sandbox.Name)
			if err != nil {
				t.Fatal(err)
			}
			if s == nil {
				t.Fatal("the fixture has no stored Sandbox")
			}
			_, err = r.Spawn(g.ctx, spec)
			var wait *runtime.AwaitingPodRound
			if !errors.As(err, &wait) || !strings.Contains(err.Error(), "prepares its recorded review commits (contract 245), and its pod was made at contract 240") {
				t.Fatalf("%s start at contract 240 = %v, want a targeted capability wait naming the pod's contract", role, err)
			}
			pod, gap, lacks := r.PodLacksReviewCommits(testTree, role)
			if !lacks || pod != loc.Sandbox.PodUID || gap.Kind != runtime.DriftRoles || !strings.Contains(err.Error(), gap.Text) {
				t.Fatalf("targeted read = %s, %+v, %t, want the old pod %s and the launch's reason", pod, gap, lacks, loc.Sandbox.PodUID)
			}
			drift, err := r.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, []claim.Role{role})
			if err != nil || slices.Contains(drift, gap) {
				t.Fatalf("the waiting review start's drift = %+v, %v, want no error and no review commits reason %+v", drift, err, gap)
			}
			for _, ordinary := range []claim.Role{claim.RoleReviewer, claim.RoleTester, claim.RoleImplementer} {
				control := launchOf(t, r, testSpec(t, otherToken, ordinary, testTree))
				if err := r.reviewRoleAwaitsCommits(control, s, g.pod(loc.Sandbox.Name)); err != nil {
					t.Errorf("%s above the unchanged floor waited: %v", ordinary, err)
				}
			}
			r.contracts.ReviewRoles = 240
			if err := r.reviewRoleAwaitsCommits(l, s, g.pod(loc.Sandbox.Name)); err != nil {
				t.Fatalf("%s at the capability waited: %v", role, err)
			}
			started, err := r.Spawn(g.ctx, spec)
			if err != nil || started.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("%s at the capability did not start in the kept pod: %+v, %v", role, started, err)
			}
		})
	}
}

// planRolesOf is the reading of the plan in force of testTree that defines roles, and of no other
// issue's (plan.Deployment.CommitsOf's read, internal/daemon's planRoleReader).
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

// plannedApps is planRolesOf as the reader of a role's App reads the plan (appauth.RoleApps.Plan).
func plannedApps(roles ...plan.PlanRole) func(context.Context, string, claim.Role) (appauth.Planned, error) {
	read := planRolesOf(roles...)
	return func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		defined, found, err := read(ctx, issue, role)
		return appauth.Planned{Defines: found, Type: defined.Type}, err
	}
}

// A role of type review the issue's plan defines is told what a pod's reviewer is told: the recorded
// head and base of its launch, by the answer its machine gives the launch of whether the role
// commits in its phase, which the plan's role of the name decides (runtime.SpawnSpec.PhaseCommits,
// plan.Deployment.CommitsInPhase, launch.reviewRole). A role of another type the plan defines is
// told neither, though its spec carries both. Where the plan and the deployment define one name,
// the plan's type decides, both ways: the plan's critic of type review over the deployment's critic
// of type testing is told them, and the plan's critic of type testing over the deployment's critic
// of type review is not.
func TestPlanReviewRolesAreToldTheirRecordedCommits(t *testing.T) {
	t.Parallel()
	const head, base = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name              string
		deployed, planned plan.Type
		told              bool
	}{
		{name: "a role of type review of the plan alone", planned: plan.TypeReview, told: true},
		{name: "a role of type testing of the plan alone", planned: plan.TypeTesting},
		{name: "the plan's review role over the deployment's testing role", deployed: plan.TypeTesting, planned: plan.TypeReview, told: true},
		{name: "the plan's testing role over the deployment's review role", deployed: plan.TypeReview, planned: plan.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			critic := plan.PlanRole{Name: "critic", Type: tc.planned}
			if tc.deployed != "" {
				deployment.Roles["critic"] = plan.RoleDef{Name: "critic", Type: tc.deployed}
			}
			g := newRig(t, nil, withOptions(func(o *Options) {
				if tc.deployed != "" {
					o.RoleApps.Deployed = appauth.DeploymentApps{"critic": appauth.Review}
				}
			}), withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(critic)))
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
			if tc.told {
				if env[workspace.ReviewHeadEnv] != head || env[workspace.ReviewBaseEnv] != base {
					t.Errorf("the critic is told %s=%q and %s=%q, want the recorded head %s and base %s, as the reviewer is",
						workspace.ReviewHeadEnv, env[workspace.ReviewHeadEnv], workspace.ReviewBaseEnv, env[workspace.ReviewBaseEnv], head, base)
				}
				return
			}
			for _, name := range []string{workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewRepositoryEnv, workspace.ReviewGitExecEnv} {
				if value, told := env[name]; told {
					t.Errorf("the critic is told %s=%q, which a review role alone is told", name, value)
				}
			}
		})
	}
}

// A role of type review the issue's plan defines starts only in a pod whose role-init prepares its
// recorded review commits, as a review role of the deployment does: its launch into a kept pod
// recorded below that capability is refused with the rule's one reason, which the targeted read
// gives too (PodLacksReviewCommits). The plan's role of type testing over the deployment's review
// role of its name starts in that same pod. Each launch carries the answer its machine gives it of
// whether the role commits in its phase, which the plan's role of the name decides
// (runtime.SpawnSpec.PhaseCommits). The pod's drift judges no role: read by the issue or for a
// claim's process, it gives neither role a review commits reason. Whether a claim's role reviews is
// the daemon's sweep's to read, by the claim's role and the plan in force (internal/daemon's
// readPodPlanRoles).
func TestAPlanReviewRoleWaitsForTheReviewCommitsCapability(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 250, Floor: 230, FirstFloor: 219, ReviewRoles: 245}
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["prober"] = plan.RoleDef{Name: "prober", Type: plan.TypeReview}
	critic, prober := plan.PlanRole{Name: "critic", Type: plan.TypeReview}, plan.PlanRole{Name: "prober", Type: plan.TypeTesting}
	planned := map[claim.Role]plan.PlanRole{"critic": critic, "prober": prober}
	options := func(o *Options) {
		o.Contracts = contracts
		o.RoleApps.Deployed = appauth.DeploymentApps{"prober": appauth.Review}
		withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, plannedApps(critic, prober))(nil, o)
	}
	g := newRig(t, nil, withOptions(options))
	g.store.plan(testTree, map[claim.Agent]claim.Role{"critic": "critic", "prober": "prober"})
	loc := g.spawn(workerSpec(t))
	r := restartedOver(t, g, loc, options)
	holdContract(t, g, r, loc.Sandbox.Name, "240")
	start := func(role claim.Role) (runtime.Locator, error) {
		token, err := claim.NewToken(testProject, testTree, role)
		if err != nil {
			t.Fatal(err)
		}
		g.launcher(token)
		spec := testSpec(t, token, role, testTree)
		defined := planned[role]
		spec.PlanRole, spec.PhaseCommits = true, runtime.PhaseCommits{Known: true, Commits: deployment.CommitsInPhase(role, &defined)}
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
		t.Fatalf("the plan's prober of type testing over the deployment's review role started = %v, want it started in the kept pod", err)
	}
	// The reasons the rule gives the critic and the prober in this pod, which the drift must not give.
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
}

// A review role's start frame carries its recorded commits (LEGION_REVIEW_HEAD,
// LEGION_REVIEW_BASE), so prepare counts them in the frame it measures before anything of the
// pod is touched, by the launch's one answer of whether the role reviews
// (runtime.SpawnSpec.PhaseCommits): a role that commits in its phase, told neither commit, launches
// with a prompt that brings its frame to shimwire.MaxFrameBytes to the byte, and the same spec of a
// role of type review, told both, is refused as a runtime.PromptTooLarge.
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
	writer.PlanRole, writer.ReviewHead, writer.ReviewBase = true, head, base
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
	_, err = r.prepare(reviewer)
	var refused *runtime.PromptTooLarge
	if !errors.As(err, &refused) || refused.Frame <= shimwire.MaxFrameBytes {
		t.Fatalf("prepare of the critic of type review with the same prompt: %v, want a PromptTooLarge whose frame counts its recorded commits", err)
	}
}

// A launch whose spec carries no answer of whether its role commits in its phase is refused before
// anything of the pod is touched, whatever the role: the runtime holds no reader of that answer of
// its own (runtime.SpawnSpec.PhaseCommits), and the zero answer read as no commits would make each
// role but the architect and the controller a review role. The same spec carrying its machine's
// answer launches.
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
	// Bounded, so a runtime that takes the spec fails here rather than waits out its launch.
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
