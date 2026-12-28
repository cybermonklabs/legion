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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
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
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitAsked(role, podUpdateRound)
	}
	asked := map[claim.Role]int{}
	for _, ask := range rig.asks() {
		asked[ask.Role]++
		text := supervise.UpdateTask(podUpdateRound, podUpdateRepositoryReason, podUpdateStart.Add(podUpdateGrace))
		if ask.Round != podUpdateRound || ask.Text != text {
			t.Errorf("the ask to the %s = %+v, want round %s with the text:\n%s", ask.Role, ask, podUpdateRound, text)
		}
		if !strings.Contains(ask.Text, podUpdateRepo) || !strings.Contains(ask.Text, podUpdateCorrectedRepo) {
			t.Errorf("the ask to the %s says %q, want it to name both %s and %s", ask.Role, ask.Text, podUpdateRepo, podUpdateCorrectedRepo)
		}
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if asked[role] != 1 {
			t.Errorf("the %s was asked %d times, want once", role, asked[role])
		}
		if p := rig.claimOf(role).Pending; p != nil {
			t.Errorf("the %s holds %+v, want no task queued for the round", role, p)
		}
	}
}

var roundTestRepository = ghrepo.MustParse(podUpdateRepo)

func TestRepositoryCorrectionReplacesThePodAndRelaunchesEveryRoleOnItsSession(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	sessions := map[claim.Role]string{}
	for _, role := range roles {
		sessions[role] = rig.claimOf(role).Session
	}
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)

	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "")
	}
	calls := rig.awaitReplacement(1, "once every role answered the correction's round")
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

	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
	}
	want := implementerLostWith(podUpdateDrift,
		keptVolumeMovedTo(podUpdateCorrectedRepo), pushedMovedTo(podUpdateCorrectedRepo))
	if messages[0] != want {
		t.Fatalf("the comment on the issue =\n%s\nwant\n%s", messages[0], want)
	}
}

func TestAPodGoneAfterASecondCorrectionNamesThePodsRepositoryAndTheRecordsNow(t *testing.T) {
	t.Parallel()
	const third = "zeta/gadgets"
	for _, tc := range []struct {
		name          string
		again, branch string
		disk, pushed  string
	}{
		{"a second move onto a third repository", third, "release/v10", keptVolumeMovedTo(third), pushedMovedTo(third)},
		{"a second move back onto the pod's repository", podUpdateRepo, "main", podUpdateKeptVolumeStays, podUpdateAtOrigin},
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

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
			}
			if want := implementerLostWith(podUpdateRepositoryReason, tc.disk, tc.pushed); messages[0] != want {
				t.Fatalf("the comment on the issue =\n%s\nwant\n%s", messages[0], want)
			}
		})
	}
}

func TestACorrectionWhileAnAccountRoundRunsNamesThePodsRepositoryWhenThePodGoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created time.Time
		disk    string
	}{
		{"a kept volume", podUpdateStart.Add(-time.Hour), keptVolumeMovedTo(podUpdateCorrectedRepo)},
		{"an ephemeral volume", time.Time{}, podUpdateDiskLost},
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

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
			}
			if want := implementerLostWith(recordedReasons(podUpdateDrift), tc.disk, pushedMovedTo(podUpdateCorrectedRepo)); messages[0] != want {
				t.Fatalf("the comment on the issue =\n%s\nwant\n%s", messages[0], want)
			}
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
	madeBefore := podUpdateStart.Add(-time.Hour)
	const (
		atOrigin      = "Work that is not on a branch at origin"
		ofThePods     = "Work that is not on a branch of the repository `" + podUpdateRepo + "`"
		heldAtOrigin  = "no branch or tag at origin holds"
		heldOfThePods = "no branch or tag of the repository `" + podUpdateRepo + "` holds"
		lost          = "The pod and its disk are gone."
		kept          = "The pod is gone. Its disk is a kept volume, and the volume is still there."
	)
	for _, tc := range []struct {
		name                     string
		keptVolumeAt             *time.Time
		corrected, fails         bool
		gone, held, work, pushed string
	}{
		{"an ephemeral disk of an issue that never moved", nil, false, false, lost, heldAtOrigin,
			atOrigin + " is lost.", podUpdateAtOrigin},
		{"a kept volume of an issue that never moved", &madeBefore, false, false, kept, heldAtOrigin,
			atOrigin + " is on that volume. The next pod of this issue mounts the volume.", podUpdateAtOrigin},
		{"a read that fails on an issue that never moved", nil, false, true, lost, heldAtOrigin,
			atOrigin + " is lost.", podUpdateAtOrigin},
		{"an ephemeral disk of an issue that moved", nil, true, false, lost, heldOfThePods,
			ofThePods + " is lost.", pushedMovedTo(podUpdateCorrectedRepo)},
		{"a kept volume of an issue that moved", &madeBefore, true, false, kept, heldOfThePods,
			keptWorkMovedTo(ofThePods, podUpdateCorrectedRepo), pushedMovedTo(podUpdateCorrectedRepo)},
		{"a read that fails on an issue that moved", nil, true, true, lost, heldOfThePods,
			ofThePods + " is lost.", pushedMovedTo(podUpdateCorrectedRepo)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queuedRole(claim.RolePlanner))
			read := "Before the replacement, the daemon read the issue workspace. " +
				"The read found work that " + tc.held + ". " +
				"The workspace held one commit that " + tc.held + ": " + passedOverCommit + "."
			if tc.fails {
				rig.rt.FailWorkspaceWork(podUpdateIssue, errPassedOverRead)
				read = "No read of the workspace could be made before the replacement. " +
					"The error of the read, in quotes, is: " + readError(errPassedOverRead) + ". " +
					"The daemon does not know if the workspace held work that " + tc.held + "."
			} else {
				rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
			}
			if tc.keptVolumeAt != nil {
				rig.rt.ScriptKeptVolume(podUpdateIssue, *tc.keptVolumeAt)
			}
			rig.drifts(roundBreakingDrift)

			rig.tick()
			rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RolePlanner, podUpdateRound)
			if tc.corrected {
				rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			}
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			rig.settleAll()
			rig.awaitReplacement(1, "once the implementer answered")

			planner := holdName(t, claim.RolePlanner) + " (queued)"
			notice := wantToldTaken(t, rig, planner)
			want := "The daemon replaced the pod of " + podUpdateIssue + " (pod " + podUpdatePod + ") for the update round " + podUpdateRound + ". " +
				"The reasons were: " + roundBreakingDrift + ". " +
				"The round was over a drift that breaks the pod, so no role could keep working in the pod. " + tc.gone + " " +
				toldTakenRoles + planner + ". " +
				read + " " + tc.work + " " + tc.pushed + " You are told this once for this replacement."
			if notice != want {
				t.Fatalf("the architect's notice =\n%s\nwant\n%s", notice, want)
			}
		})
	}
}

const (
	podUpdatePushedUnread = "Work that each role pushed before the pod went " +
		"is on the issue branch of the repository `" + podUpdateRepo + "`. " +
		"The daemon could not read the repository that this issue's record holds now. " +
		"It does not know which repository is origin in the new pod. " +
		"To see that work, each role must read the issue branch of the repository `" + podUpdateRepo + "`."
	podUpdateKeptVolumeUnread = "The pod's disk is a kept volume, and the volume is still there. " +
		"Work that these roles did not push is on that volume, " +
		"in the workspace of `" + podUpdateRepo + "` at `" + podUpdateOldWorkspace + "`. " +
		"The next pod of this issue mounts the volume. " +
		"If that pod makes a workspace of a different repository, " +
		"read that work at `" + podUpdateOldWorkspace + "` in that pod. " +
		"Put that work on the issue branch in the new workspace. Then push the issue branch."
)

func TestAPodGoneWhileTheRecordCannotBeReadNamesThePodsRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created time.Time
		disk    string
	}{
		{"a kept volume", podUpdateStart.Add(-time.Hour), podUpdateKeptVolumeUnread},
		{"an ephemeral volume", time.Time{}, podUpdateDiskLost},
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

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
			}
			if want := implementerLostWith(podUpdateDrift, tc.disk, podUpdatePushedUnread); messages[0] != want {
				t.Fatalf("the comment on the issue =\n%s\nwant\n%s", messages[0], want)
			}
		})
	}
}

func TestAReplacementWhileTheRecordCannotBeReadNamesThePodsRepository(t *testing.T) {
	t.Parallel()
	const held = "no branch or tag of the repository `" + podUpdateRepo + "` holds"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queuedRole(claim.RolePlanner))
	rig.s.runtime = &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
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

	planner := holdName(t, claim.RolePlanner) + " (queued)"
	notice := wantToldTaken(t, rig, planner)
	want := "The daemon replaced the pod of " + podUpdateIssue + " (pod " + podUpdatePod + ") for the update round " + podUpdateRound + ". " +
		"The reasons were: " + roundBreakingDrift + ". " +
		"The round was over a drift that breaks the pod, so no role could keep working in the pod. The pod and its disk are gone. " +
		toldTakenRoles + planner + ". " +
		"Before the replacement, the daemon read the issue workspace. " +
		"The read found work that " + held + ". " +
		"The workspace held one commit that " + held + ": " + passedOverCommit + ". " +
		"Work that is not on a branch of the repository `" + podUpdateRepo + "` is lost. " + podUpdatePushedUnread +
		" You are told this once for this replacement."
	if notice != want {
		t.Fatalf("the architect's notice =\n%s\nwant\n%s", notice, want)
	}
}

func TestARepositoryCorrectionReplacesThePodWhateverItsReadFinds(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	const held = "no branch or tag of the repository `" + podUpdateRepo + "` holds"
	for _, tc := range []struct {
		name           string
		corrected      bool
		work           runtime.WorkspaceWork
		replaced, told bool
	}{
		{"a correction over a read that finds work", true, roundUnpushed, true, true},
		{"a correction over a clean read", true, roundClean, true, false},
		{"control: the controller's round over a read that finds work", false, roundUnpushed, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, tc.work)
			if tc.corrected {
				rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
			} else {
				newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
			}
			rig.tick()
			for _, role := range roles {
				if c := rig.awaitAsked(role, podUpdateRound); runtime.Breaks(c.UpdateReasons) != tc.corrected {
					t.Fatalf("the %s's round records the reasons %q, want them to break the pod only for a correction", role, c.UpdateReasons)
				}
			}
			for _, role := range roles {
				rig.signal(role, "a1b2c3d")
			}
			rig.settleAll()
			if !tc.replaced {
				for _, role := range roles {
					rig.awaitSwept(role, "its round to end with the pod kept", func(c supervise.Claim) bool { return c.UpdateRound == "" })
				}
				if replaced := rig.replacements(); len(replaced) != 0 {
					t.Fatalf("the pod was replaced %d times, want none: the controller's round, which does not break the pod, kept it", len(replaced))
				}
				if reason, _ := rig.keptReason(); reason == "" {
					t.Fatalf("the issue holds no decline row, want the pod kept for the work its read found")
				}
				return
			}
			rig.awaitReplacement(1, "of the pod of the correction's round")
			if reason, _ := rig.keptReason(); reason != "" {
				t.Fatalf("the issue's decline row reads %q, want none: a correction's round never keeps its pod", reason)
			}
			if !tc.told {
				if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
					t.Fatalf("the architect was told %+v, want no workspace-taken notice", told)
				}
				return
			}
			notice := wantToldTaken(t, rig)
			for _, want := range []string{
				"The workspace held one commit that " + held + ": " + passedOverCommit + ".",
				"Work that is not on a branch of the repository `" + podUpdateRepo + "` is lost.",
				pushedMovedTo(podUpdateCorrectedRepo) + " You are told this once for this replacement.",
			} {
				if !strings.Contains(notice, want) {
					t.Errorf("the notice does not say %q:\n%s", want, notice)
				}
			}
			if strings.Contains(notice, "at origin") {
				t.Errorf("the notice names work at origin, which in the new pod is %s and holds none of it:\n%s", podUpdateCorrectedRepo, notice)
			}
		})
	}
}

func TestARepositoryCorrectionsReplacementFinishedAfterARestartNamesTheRecordedRepository(t *testing.T) {
	t.Parallel()
	const third, thirdBranch = "zeta/gadgets", "release/v10"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.rt.FailReplacePodAfterItsSuspension(errWaitedOut)
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	rig.tick()
	for _, role := range landedRoles {
		rig.awaitAsked(role, podUpdateRound)
	}
	for _, role := range landedRoles {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()
	rig.awaitReplacement(1, "for the call whose wait ran out once its suspension landed")

	var held string
	if err := rig.pool.QueryRow(rig.ctx, `select coalesce(record->>'repository', '') from pod_replacements where issue = $1`, podUpdateIssue).Scan(&held); err != nil {
		t.Fatalf("read the record of the replacement: %v", err)
	}
	if held != podUpdateRepo {
		t.Fatalf("the record of the replacement holds the repository %q, want %s, the one the round's pod was built from", held, podUpdateRepo)
	}
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 0 {
		t.Fatalf("the architect was told %+v before the record was finished, want nothing yet", told)
	}

	rig.corrects(third, thirdBranch)
	next := restartedOverIt(rig)
	for _, role := range landedRoles {
		next.awaitSwept(role, "its round to end as the replacement it was", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	told := next.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice", told)
	}
	for _, want := range []string{
		"The workspace held one commit that no branch or tag of the repository `" + podUpdateRepo + "` holds: " + passedOverCommit + ".",
		pushedMovedTo(third) + " You are told this once for this replacement.",
	} {
		if !strings.Contains(told[0].Reason, want) {
			t.Errorf("the notice does not say %q:\n%s", want, told[0].Reason)
		}
	}
}

func tokensOf(claims []supervise.Claim) []claim.Token {
	tokens := make([]claim.Token, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}
