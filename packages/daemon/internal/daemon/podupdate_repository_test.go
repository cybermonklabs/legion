package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	podUpdateCorrectedRepo    = "zeta/tools"
	podUpdateCorrectedBranch  = "release/v9"
	podUpdateRepositoryReason = runtime.BreakingDrift + "repository " + podUpdateRepo + ", now " + podUpdateCorrectedRepo
)

type recordSpecs struct {
	read func(ctx context.Context, key string) (*record.Issue, error)
}

func (s recordSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	recorded, err := s.read(ctx, c.Issue)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("the record of %s: %w", c.Issue, err)
	}
	if recorded == nil {
		return runtime.SpawnSpec{}, nil
	}
	repo, err := recorded.Repository()
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	return runtime.SpawnSpec{Repository: repo, DefaultBranch: recorded.DefaultBranch}, nil
}

func (r *podUpdateRig) corrects(repo, branch string) {
	r.t.Helper()
	correctRecord(r.t, r.pool, r.records, podUpdateIssue, repo, branch, r.clock.Now())
}

func (r *podUpdateRig) podRepository(repo string) {
	for _, token := range r.tokens {
		r.rt.ScriptPodRepository(token, repo)
	}
}

func TestRepositoryCorrectionOpensAnUpdateRoundNamingBothRepositories(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)

	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		c := rig.awaitRound(role, podUpdateRound)
		if c.UpdateReasons != podUpdateRepositoryReason {
			t.Errorf("%s UpdateReasons = %q, want %q", role, c.UpdateReasons, podUpdateRepositoryReason)
		}
		if !strings.Contains(c.UpdateReasons, podUpdateRepo) || !strings.Contains(c.UpdateReasons, podUpdateCorrectedRepo) {
			t.Errorf("the %s's round says %q, want it to name both %s and %s", role, c.UpdateReasons, podUpdateRepo, podUpdateCorrectedRepo)
		}
		if c.Pending != nil {
			t.Errorf("the %s holds %+v, want no task queued for the round", role, c.Pending)
		}
	}
	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the round queued update asks %+v, want none", asks)
	}
}

var roundTestRepository = ghrepo.MustParse(podUpdateRepo)

type checkoutReplacementRuntime struct {
	*fake.Runtime
	replace func(context.Context, string, string, ghrepo.Repository, string, func(context.Context) error) error
}

func (r checkoutReplacementRuntime) ReplaceIssuePodInRepository(ctx context.Context, issue, pod string, repo ghrepo.Repository, branch string, due func(context.Context) error) error {
	return r.replace(ctx, issue, pod, repo, branch, due)
}

func TestRepositoryCorrectionReplacesThePodAndRelaunchesEveryRoleOnItsSession(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	sessions := map[claim.Role]string{}
	for _, role := range roles {
		sessions[role] = rig.claimOf(role).Session
	}
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	destination := ghrepo.MustParse(podUpdateCorrectedRepo)
	rig.s.plan.repository = func(_ context.Context, issue string) (ghrepo.Repository, string, error) {
		if issue != podUpdateIssue {
			return ghrepo.Repository{}, "", fmt.Errorf("read the checkout of %s, want %s", issue, podUpdateIssue)
		}
		return destination, podUpdateCorrectedBranch, nil
	}
	old := podKnown(rig.claimOf(claim.RoleImplementer))
	checked := make(chan struct{}, 1)
	rig.s.runtime = checkoutReplacementRuntime{rig.rt, func(ctx context.Context, issue, pod string, repo ghrepo.Repository, branch string, due func(context.Context) error) error {
		if issue != podUpdateIssue || pod != podUpdatePod || repo != destination || branch != podUpdateCorrectedBranch {
			t.Errorf("replace %s pod %s with %s at %s, want %s pod %s with %s at %s",
				issue, pod, repo, branch, podUpdateIssue, podUpdatePod, destination, podUpdateCorrectedBranch)
		}
		select {
		case checked <- struct{}{}:
		default:
			t.Error("the runtime was asked twice for the replacement checkout")
		}
		return rig.rt.ReplacePod(ctx, old, due)
	}}

	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "")
	}
	calls := rig.awaitReplacement(1, "once every role answered the correction's round")
	select {
	case <-checked:
	default:
		t.Fatal("the sweep did not give the runtime the replacement checkout")
	}
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of pod %s", calls[0].Pod, podUpdatePod)
	}

	rig.podRepository(podUpdateCorrectedRepo)
	for _, role := range roles {
		rig.displacedInto(role, podUpdateReplacementPod)
	}
	for _, role := range roles {
		c := rig.claimOf(role)
		if c.Session != sessions[role] {
			t.Errorf("the %s came back on session %q, want its own %q: a replacement keeps every role's session", role, c.Session, sessions[role])
		}
	}
	for _, call := range rig.rt.CallsOf("Resume") {
		if call.Spec.Repository.String() != podUpdateCorrectedRepo || call.Spec.DefaultBranch != podUpdateCorrectedBranch {
			t.Errorf("the relaunch of %s works %s at %s, want %s at %s: the launch after the replacement is built from the record",
				call.Spec.Claim, call.Spec.Repository, call.Spec.DefaultBranch, podUpdateCorrectedRepo, podUpdateCorrectedBranch)
		}
		if call.Spec.ResumeSessionFile == "" || call.Previous == nil {
			t.Errorf("the %s was started afresh (session file %q, previous %+v), want it resumed on its recorded session",
				call.Spec.Claim, call.Spec.ResumeSessionFile, call.Previous)
		}
	}
	if len(rig.rt.CallsOf("Spawn")) != 0 {
		t.Errorf("the replacement started %d fresh agents, want none: every role keeps its session", len(rig.rt.CallsOf("Spawn")))
	}

	rig.tick()
	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s is in round %q after its pod was replaced, want none", role, c.UpdateRound)
		}
	}
	rig.awaitReplacement(1, "after the pod and the record agree again")
}

func TestRepositoryCorrectionOpensOneRoundForTheWholeGroup(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)

	rig.tick()

	for _, role := range roles {
		c := rig.awaitRound(role, podUpdateRound)
		if c.UpdateReasons != podUpdateRepositoryReason {
			t.Errorf("%s UpdateReasons = %q, want the one reason %q", role, c.UpdateReasons, podUpdateRepositoryReason)
		}
	}
	if asked := rig.rt.CallsOf("PodRepository"); len(asked) != 1 {
		t.Errorf("the sweep asked what the pod was built from %d times, want once for the group: every role runs in the one pod", len(asked))
	}
	if asked := rig.rt.CallsOf("PodDrift"); len(asked) != len(roles) {
		t.Errorf("the sweep asked PodDrift %d times, want %d: that reason is read per claim", len(asked), len(roles))
	}
}

func TestRepositoryCorrectionAddsNoReasonWhereNothingDisagrees(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pod      string
		recorded string
		renames  ghrepo.Renames
		unread   bool
	}{
		"the record and the pod on one name": {
			pod: podUpdateRepo,
		},
		"the pod naming it in GitHub's capitals": {
			pod: "Acme/Widgets",
		},
		"the record on the other name of a configured rename": {
			pod:      podUpdateRepo,
			recorded: "zeta/widgets",
			renames:  ghrepo.MustRenames(ghrepo.MustRename(podUpdateRepo, "zeta/widgets")),
		},
		"a pod that was built from no repository": {
			pod:      "",
			recorded: podUpdateCorrectedRepo,
		},
		"a runtime that cannot be asked what the pod holds": {
			pod:      podUpdateRepo,
			recorded: podUpdateCorrectedRepo,
			unread:   true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if !tc.renames.IsZero() {
				rig.s.plan.repositories = newRepositories("LEGION", tc.renames)
			}
			if tc.recorded != "" {
				rig.corrects(tc.recorded, podUpdateCorrectedBranch)
			}
			rig.podRepository(tc.pod)
			if tc.unread {
				rig.rt.FailPodRepository(errors.New("the cluster did not answer for this pod"))
			}

			rig.tick()

			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				if c := rig.claimOf(role); c.UpdateRound != "" {
					t.Errorf("the %s is in round %q for reasons %q, want no round at all", role, c.UpdateRound, c.UpdateReasons)
				}
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times, want never", len(calls))
			}
		})
	}
}

func TestTheRenamePassAndTheEventAfterItNamingTheOldNameCorrectNothingAndReplaceNoPod(t *testing.T) {
	t.Parallel()
	const renamedTo = "zeta/widgets"
	renames := ghrepo.MustRenames(ghrepo.MustRename(podUpdateRepo, renamedTo))
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.s.plan.repositories = newRepositories("LEGION", renames)
	ctx := context.Background()
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, podUpdateIssue, podUpdateRepo, renamedTo)
		return err
	}); err != nil {
		t.Fatalf("the rename pass's write of %s: %v", podUpdateIssue, err)
	}
	rig.podRepository(podUpdateRepo)

	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, RepositoryRenames: renames,
		Steps: config.DesignGateOff.Steps(), Clock: rig.clock.Now}, quietLogger(), workflowtest.Core)
	stillOld := intake.DispatchIssue{Key: podUpdateIssue, ResolvedRepo: podUpdateRepo,
		RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main"}}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := rig.records.Issue(ctx, tx, podUpdateIssue)
		if err != nil {
			return err
		}
		return engine.ApplyRepositoryChange(ctx, tx, *stored, stillOld)
	}); err != nil {
		t.Fatalf("the event naming %s after the rename pass: %v", podUpdateRepo, err)
	}
	got := recordOf(t, rig.pool, rig.records, podUpdateIssue)
	if got.Repo != renamedTo || got.RepoCorrection != nil || got.RepoChange != nil {
		t.Fatalf("%s = %+v, want it on %s with no correction and nothing waiting: the pair is one repository", podUpdateIssue, got, renamedTo)
	}

	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s is in round %q for reasons %q, want no round: the pod is on the record's repository under its old name",
				role, c.UpdateRound, c.UpdateReasons)
		}
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times, want never", len(calls))
	}
}

func TestThePodsRepositoryIsReadThroughTheSameClaimInAnyOrder(t *testing.T) {
	t.Parallel()
	rt := fake.NewRuntime()
	architect := claim.Token(podUpdateIssue + "-architect")
	implementer := claim.Token(podUpdateIssue + "-implementer")
	reviewer := claim.Token(podUpdateIssue + "-reviewer")
	rt.ScriptPodRepository(architect, "example/stale")
	rt.ScriptIssuePod(podUpdateIssue, "pod-1")
	rt.ScriptPodRepository(implementer, podUpdateRepo)
	rt.ScriptPodRepository(reviewer, podUpdateCorrectedRepo)
	claims := []supervise.Claim{
		{Token: reviewer, Issue: podUpdateIssue, Locator: podUpdateLocator(reviewer, podUpdateIssue, "pod-1")},
		{Token: architect, Issue: podUpdateIssue, AwaitsPod: podUpdateLocator(architect, podUpdateIssue, "pod-1")},
		{Token: implementer, Issue: podUpdateIssue, Locator: podUpdateLocator(implementer, podUpdateIssue, "pod-1")},
	}
	reversed := slices.Clone(claims)
	slices.Reverse(reversed)
	for _, order := range [][]supervise.Claim{claims, reversed} {
		got, err := podRepository(context.Background(), rt, slices.Values(order))
		if err != nil || got != podUpdateRepo {
			t.Fatalf("the pod read through claims in the order %v answered %q (%v), want %s through %s, the lowest token that records a process",
				tokensOf(order), got, err, podUpdateRepo, implementer)
		}
	}
}

func TestThePodsRepositoryUsesAnAwaitedLocatorOnlyForItsConfirmedLivePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		live string
		read bool
		want string
	}{
		{name: "unread"},
		{name: "gone", read: true},
		{name: "different pod", live: "other-pod", read: true},
		{name: "same live pod", live: "awaited-pod", read: true, want: podUpdateRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := fake.NewRuntime()
			token := mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)
			loc := podUpdateLocator(token, podUpdateIssue, "awaited-pod")
			claims := []supervise.Claim{{Token: token, Issue: podUpdateIssue, AwaitsPod: loc}}
			rt.ScriptPodRepository(token, podUpdateRepo)
			if tc.read {
				rt.ScriptIssuePod(podUpdateIssue, tc.live)
			}
			got, err := podRepository(t.Context(), rt, slices.Values(claims))
			if err != nil || got != tc.want {
				t.Fatalf("repo from awaited pod = %q, err=%v, want %q", got, err, tc.want)
			}
			calls := rt.CallsOf("PodRepository")
			if tc.want == "" && len(calls) != 0 {
				t.Fatalf("repository was read through an unconfirmed pod: %+v", calls)
			}
			if tc.want != "" && (len(calls) != 1 || podOf(calls[0].Pod.Locator) != "awaited-pod") {
				t.Fatalf("repository read did not use its confirmed awaited locator: %+v", calls)
			}
		})
	}
}

func TestAPodGoneOnARepositoryRoundReadsThePodsRepositoryOffTheRound(t *testing.T) {
	t.Parallel()
	roles := []podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}
	for i := range roles {
		roles[i].round, roles[i].reasons, roles[i].repository = podUpdateRound, podUpdateDrift, podUpdateRepo
	}
	roles[1].signalled = true
	rig := newPodUpdateRig(t, roles...)
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))

	rig.tickBackIn(podUpdateReplacementPod)

	assertImplementerLost(t, rig, podUpdateDrift, true, podUpdateCorrectedRepo)
}

func TestAPodGoneAfterASecondCorrectionEndsTheOldRound(t *testing.T) {
	t.Parallel()
	const third = "zeta/gadgets"
	for _, tc := range []struct {
		name          string
		again, branch string
	}{
		{"a second move onto a third repository", third, "release/v10"},
		{"a second move back onto the pod's repository", podUpdateRepo, "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))

			rig.tick()
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RoleTester, podUpdateRound)
			rig.corrects(tc.again, tc.branch)
			rig.signal(claim.RoleTester, "a1b2c3d")
			rig.tickBackIn(podUpdateReplacementPod)

			assertImplementerLost(t, rig, podUpdateRepositoryReason, true, tc.again)
		})
	}
}

func TestACorrectionWhileAnAccountRoundRunsKeepsItsOriginalRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created time.Time
	}{
		{"a kept volume", podUpdateStart.Add(-time.Hour)},
		{"an ephemeral volume", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.drifts(podUpdateDrift)
			if !tc.created.IsZero() {
				rig.rt.ScriptKeptVolume(podUpdateIssue, tc.created)
			}

			rig.tick()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				c := rig.awaitRound(role, podUpdateRound)
				if want := recordedReasons(podUpdateDrift); c.UpdateReasons != want || c.UpdateRepository != ghrepo.MustParse(podUpdateRepo) {
					t.Errorf("the %s's round records the reasons %q and the repository %q, want %q and %s, its pod's",
						role, c.UpdateReasons, c.UpdateRepository, want, podUpdateRepo)
				}
			}
			rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			rig.signal(claim.RoleTester, "a1b2c3d")
			rig.tickBackIn(podUpdateReplacementPod)

			assertImplementerLost(t, rig, recordedReasons(podUpdateDrift), !tc.created.IsZero(), podUpdateCorrectedRepo)
		})
	}
}

func TestARoundOpensOnlyOnATickThatReadThePodsRepository(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.rt.FailPodRepository(errors.New("the cluster did not answer for this pod"))

	rig.tick()
	for _, role := range roles {
		rig.awaitPosted(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("after the tick whose repository read failed, the %s is in round %q for reasons %q with the repository %q, want no round",
				role, c.UpdateRound, c.UpdateReasons, c.UpdateRepository)
		}
	}

	rig.rt.FailPodRepository(nil)
	rig.tick()
	for _, role := range roles {
		c := rig.awaitRound(role, podUpdateRound)
		if want := recordedReasons(podUpdateDrift); c.UpdateReasons != want || c.UpdateRepository != ghrepo.MustParse(podUpdateRepo) {
			t.Errorf("the %s's round records the reasons %q and the repository %q, want %q and %s, its pod's",
				role, c.UpdateReasons, c.UpdateRepository, want, podUpdateRepo)
		}
	}
}

func TestAReplacementOverAPassedOverRoleNamesThePodsRepositoryWhereTheIssueMoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, destination string
		kept              bool
	}{
		{"original repository and ephemeral disk", podUpdateRepo, false},
		{"original repository and kept disk", podUpdateRepo, true},
		{"corrected repository and ephemeral disk", podUpdateCorrectedRepo, false},
		{"corrected repository and kept disk", podUpdateCorrectedRepo, true},
		{"unreadable destination and ephemeral disk", "", false},
		{"unreadable destination and kept disk", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queuedRole(claim.RolePlanner))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
			if tc.kept {
				rig.rt.ScriptKeptVolume(podUpdateIssue, podUpdateStart.Add(-time.Hour))
			}
			rig.drifts(roundBreakingDrift)
			rig.tick()
			rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RolePlanner, podUpdateRound)
			switch tc.destination {
			case podUpdateCorrectedRepo:
				rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			case "":
				rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
					return "", errors.New("the issue repository could not be read")
				}
			}
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			rig.settleAll()
			calls := rig.awaitReplacement(1, "once the implementer answered")
			if calls[0].Pod.Claim != rig.tokens[claim.RoleImplementer] || podOf(calls[0].Pod.Locator) != podUpdatePod {
				t.Fatalf("ReplacePod used %+v, want the implementer's process in %s", calls[0].Pod, podUpdatePod)
			}
			rig.awaitClaim(claim.RoleImplementer, "the replacement to end its round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			line := scopedReplacementOutcome(t, rig)
			if line["issue"] != podUpdateIssue || line["round"] != podUpdateRound || line["pod"] != podUpdatePod ||
				line["reasons"] != roundBreakingDrift || line["repository"] != podUpdateRepo {
				t.Fatalf("replacement identified the wrong issue, round, pod, reason or original repository: %+v", line)
			}
			wantRetainedVolume(t, line, tc.kept)
			guidance := fmt.Sprint(line["recoveryGuidance"])
			switch tc.destination {
			case podUpdateRepo:
				assertNoticeFacts(t, guidance, "fetch each task's assigned branch at origin")
			case podUpdateCorrectedRepo:
				assertNoticeFacts(t, guidance, "In the new pod, origin is the repository `"+podUpdateCorrectedRepo+"`.",
					"fetch each task's assigned branch from the repository `"+podUpdateRepo+"`")
			case "":
				assertNoticeFacts(t, guidance, "could not read the repository", "does not know which repository is origin",
					"fetch each task's assigned branch from the repository `"+podUpdateRepo+"`")
			}
			if wantPath := tc.kept && tc.destination != podUpdateRepo; strings.Contains(guidance, podUpdateOldWorkspace) != wantPath {
				t.Errorf("recovery guidance = %q, want original path present=%t", guidance, wantPath)
			}
			assertNoticeFacts(t, guidance, "Fetch any recovery ref separately")
			if reads := len(rig.rt.CallsOf("WorkspaceWork")) + len(rig.rt.CallsOf("PodWorkspaceWork")); reads != 0 {
				t.Errorf("the round used %d workspace reads, want none", reads)
			}
			if _, present := line["workspaceHead"]; present || strings.Contains(guidance, passedOverCommit) || strings.Contains(guidance, passedOverHead) {
				t.Errorf("the replacement reported unverified workspace data: %+v", line)
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Errorf("confirmed replacement sent an unexpected departure report: %q", messages)
			}
		})
	}
}

func TestAPodGoneWhileTheRecordCannotBeReadEndsTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created time.Time
	}{
		{"a kept volume", podUpdateStart.Add(-time.Hour)},
		{"an ephemeral volume", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roles := []podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}
			for i := range roles {
				roles[i].round, roles[i].reasons, roles[i].repository = podUpdateRound, podUpdateDrift, podUpdateRepo
			}
			roles[1].signalled = true
			rig := newPodUpdateRig(t, roles...)
			if !tc.created.IsZero() {
				rig.rt.ScriptKeptVolume(podUpdateIssue, tc.created)
			}
			rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
				return "", errors.New("the store did not answer")
			}

			rig.tickBackIn(podUpdateReplacementPod)

			assertImplementerLost(t, rig, podUpdateDrift, !tc.created.IsZero(), "")
		})
	}
}

func TestAReplacementSettlesWhenItsRepositoryBecomesUnreadable(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queuedRole(claim.RolePlanner))
	rig.s.runtime = &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.drifts(roundBreakingDrift)

	rig.tick()
	rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RolePlanner, podUpdateRound)
	rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
		if len(rig.replacements()) > 0 {
			return "", errors.New("the store did not answer")
		}
		return podUpdateRepo, nil
	}
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	rig.awaitReplacement(1, "once the implementer answered")

	rig.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(lines) != 1 {
		t.Fatalf("replacement lines = %+v, want one", lines)
	} else {
		if lines[0]["repository"] != podUpdateRepo || lines[0]["pod"] != podUpdatePod {
			t.Errorf("replacement identifies the wrong original repository or pod: %+v", lines[0])
		}
		assertNoticeFacts(t, fmt.Sprint(lines[0]["recoveryGuidance"]), "could not read the repository",
			"does not know which repository is origin", "fetch each task's assigned branch from the repository `"+podUpdateRepo+"`")
	}
}

func TestARepositoryCorrectionBreaksItsPodButAnExplicitRequestDoesNot(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, tc := range []struct {
		name      string
		corrected bool
	}{
		{"repository correction", true},
		{"explicit request", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if tc.corrected {
				rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			} else {
				newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
			}
			for _, role := range roles {
				rig.reportsBackgroundWork(role, "subagent")
			}
			rig.tick()
			for _, role := range roles {
				if c := rig.awaitInRound(role, podUpdateRound); runtime.Breaks(c.UpdateReasons) != tc.corrected {
					t.Fatalf("the %s's round records the reasons %q, want them to break the pod only for a correction", role, c.UpdateReasons)
				}
			}
			rig.tick()
			for _, role := range roles {
				rig.signal(role, "a1b2c3d")
			}
			rig.settleAll()
			rig.awaitReplacement(1, "once nothing holds the pod")
			rig.awaitClaim(claim.RoleImplementer, "the replacement to end its round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			scopedReplacementOutcome(t, rig)
			if messages := rig.messages(); len(messages) != 0 {
				t.Errorf("confirmed replacement sent an unexpected departure report: %q", messages)
			}
		})
	}
}

func TestARepositoryCorrectionSettlesItsRecordedTargetAfterRestart(t *testing.T) {
	t.Parallel()
	const third, thirdBranch = "zeta/gadgets", "release/v10"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.FailReplacePodAfterItsSuspension(errWaitedOut)
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	rig.tick()
	for _, role := range landedRoles {
		rig.awaitInRound(role, podUpdateRound)
	}
	for _, role := range landedRoles {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()
	rig.awaitReplacement(1, "for the call whose wait ran out once its suspension landed")

	rows, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(rows) != 1 || rows[0].PodUID != podUpdatePod {
		t.Fatalf("pending replacements = %+v, %v; want one for %s", rows, err, podUpdatePod)
	}

	rig.corrects(third, thirdBranch)
	next := restartedOverIt(rig)
	// The restarted rig's supervision logs nowhere, and the replacement's outcome is its log line.
	next.s.log = next.log
	for _, role := range landedRoles {
		next.awaitSwept(role, "its round to end as the replacement it was", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if calls, pending := next.replacements(), next.replacementRecords(); len(calls) != 0 || pending != 0 {
		t.Fatalf("after restart, replacement calls = %v and pending records = %d, want none", calls, pending)
	}
	if messages := next.messages(); len(messages) != 0 {
		t.Fatalf("a confirmed replacement was reported as an unexpected pod disappearance: %q", messages)
	}
	line := scopedReplacementOutcome(t, next)
	if line["repository"] != podUpdateRepo || line["pod"] != podUpdatePod || line["round"] != podUpdateRound {
		t.Errorf("replay identifies the wrong original repository, pod or round: %+v", line)
	}
	assertNoticeFacts(t, fmt.Sprint(line["recoveryGuidance"]), "In the new pod, origin is the repository `"+third+"`.",
		"fetch each task's assigned branch from the repository `"+podUpdateRepo+"`")
}

func tokensOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}
