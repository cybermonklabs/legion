package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAReviewersLaunchKeepsThePodUntilItsGeneralReplacement(t *testing.T) {
	t.Parallel()
	contracts := Contracts{Daemon: 240, Floor: 230}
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
	for _, name := range []string{
		workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewBaseRefEnv, workspace.ReviewCheckoutOnlyEnv,
		workspace.ReviewGitExecEnv, "LEGION_REVIEW_COMPARISON",
		workspace.TaskWorktreeNameVariable, workspace.TaskWorktreeHeadVariable,
	} {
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
		shared, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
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
