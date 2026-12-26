package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const taskRoundRole = claim.RoleReviewer

func registerTaskRoundMember(rig *podUpdateRig) {
	rig.t.Helper()
	rig.suspendByOperator(taskRoundRole)
	token := rig.tokens[taskRoundRole]
	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[taskRoundRole] = conn
	loc := podUpdateLocator(token, podUpdateIssue, podUpdateKeyedPod)
	loc.Sandbox.Name = keyedSandboxOf(rig.t)
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *loc})
	rig.handle(taskRoundRole, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	rig.registerInto(taskRoundRole, podUpdateKeyedPod)
	if c := rig.claimOf(taskRoundRole); c.Locator.Sandbox.Name != loc.Sandbox.Name || !slices.Contains(c.RegisteredPods.Pods, podUpdateKeyedPod) {
		rig.t.Fatalf("the reviewer is not registered in the task Sandbox: %+v %+v", c.Locator, c.RegisteredPods)
	}
}

func openTaskRound(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, taskRoundRole))
	registerTaskRoundMember(rig)
	rig.rt.ScriptPodDrift(rig.tokens[taskRoundRole], breaking(roundBreakingDrift)...)
	round := supervise.PodRound(podUpdateKeyedPod)
	rig.tick()
	rig.awaitRound(taskRoundRole, round)
	return rig
}

func askTaskRound(rig *podUpdateRig) {
	rig.t.Helper()
	c := rig.claimOf(taskRoundRole)
	rig.s.askRound(rig.ctx, podUpdateIssue, []supervise.Claim{c}, c.UpdateRound, podUpdateKeyedPod, rig.s.roundClockAt(rig.clock.Now(), podPause{}))
	rig.runLane()
	rig.settleAll()
	if asked := rig.claimOf(taskRoundRole); asked.UpdateTaskedAt == nil {
		rig.t.Fatal("the task round's ask did not reach the reviewer")
	}
}

func (r *podUpdateRig) taskRoundDisks(sharedKept, taskKept bool) {
	r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	r.s.runtime = &perPodReadsRuntime{Runtime: r.rt, kept: map[string]bool{
		"": sharedKept, sharedSandboxOfUpdateRig(): sharedKept, keyedSandboxOf(r.t): taskKept,
	}}
}

func (r *podUpdateRig) wantNoticeOfLostTaskDisk() {
	r.t.Helper()
	r.rt.ScriptPodGone(r.tokens[taskRoundRole], true)
	r.tick()
	r.settleAll()
	messages := r.messages()
	if len(messages) != 1 {
		r.t.Fatalf("want one notice of the gone task pod, got %v: %s", messages, r.logs.String())
	}
	if strings.Contains(messages[0], podUpdateKeptVolumeStays) || !strings.Contains(messages[0], podUpdateDiskLost) {
		r.t.Errorf("the notice did not report the loss of the task pod's disk: %s", messages[0])
	}
}

func TestAGoneTaskPodsNoticeReportsItsOwnDisk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		suspended, sharedKept bool
	}{
		{"suspended_only_shared_kept", true, true},
		{"suspended_neither_kept", true, false},
		{"located_only_shared_kept", false, true},
		{"located_neither_kept", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := openTaskRound(t)
			askTaskRound(rig)
			if tc.suspended {
				rig.suspendByOperator(taskRoundRole)
			}
			if c := rig.claimOf(taskRoundRole); !unansweredMember(c, supervise.PodRound(podUpdateKeyedPod)) || (podLocator(c) == nil) != tc.suspended {
				t.Fatalf("the reviewer is %s at %+v, want an unanswered member (suspended: %t)", c.State, podLocator(c), tc.suspended)
			}
			rig.taskRoundDisks(tc.sharedKept, false)
			rig.wantNoticeOfLostTaskDisk()
		})
	}
}

func TestAGoneTaskPodsNoticeReportsItsOwnDiskAfterRestart(t *testing.T) {
	t.Parallel()
	rig := openTaskRound(t)
	askTaskRound(rig)
	rig.suspendByOperator(taskRoundRole)
	rig = rig.restart()
	rig.taskRoundDisks(true, false)
	rig.wantNoticeOfLostTaskDisk()
}

func TestATaskPodsOpenRoundStaysSeparateFromTheSharedPod(t *testing.T) {
	t.Parallel()
	rig := openTaskRound(t)
	rig.suspendByOperator(taskRoundRole)
	rig = rig.restart()
	rig.taskRoundDisks(true, false)
	claims, err := snapshotClaims(rig.ctx, rig.st, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	key, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
	check := func(when string) {
		t.Helper()
		scopes := podScopes(claims)
		at := scopeOfRound(scopes, round)
		if at < 0 {
			t.Fatalf("%s: no scope contains the task round", when)
		}
		scope := scopes[at]
		if scope.keyed != key || len(scope.claims) != 1 || scope.claims[0].Token != rig.tokens[taskRoundRole] {
			t.Errorf("%s: the task round is grouped under Sandbox %q with roles %v; want only the reviewer under %q", when, scope.keyed, namesOf(scope.claims), key)
		}
	}
	check("after restart with no task Sandbox")
	at := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == rig.tokens[taskRoundRole] })
	if at < 0 || claims[at].Locator != nil || claims[at].UpdateRound != round {
		t.Fatalf("the store did not restore the suspended member of %s", round)
	}
	claims[at].Locator = podUpdateLocator(claims[at].Token, podUpdateIssue, podUpdatePod)
	check("after the reviewer gets a locator in the shared pod")
}

func TestARecoveredTaskReplacementReportsItsDiskWithoutAnyRoundMembers(t *testing.T) {
	t.Parallel()
	rig := openTaskRound(t)
	askTaskRound(rig)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	lift := rig.refuseWorkspaceTaken()
	rig.signal(taskRoundRole, "a1b2c3d")
	rig.settleAll()
	rig.tick()
	rig.awaitReplacement(1, "of the task pod, whose notice could not be queued")
	rig.settleAll()
	if n := rig.replacementRecords(); n != 1 {
		t.Fatalf("the store holds %d replacement records, want the task round's record", n)
	}
	round := supervise.PodRound(podUpdateKeyedPod)
	rig.s.endPodUpdates(podUpdateIssue, []supervise.Claim{rig.claimOf(taskRoundRole)}, round)
	rig.awaitClaim(taskRoundRole, "the round to end before recovery", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	lift()

	rig = rig.restart()
	rig.taskRoundDisks(false, true)
	rig.rt.ScriptSuspendedOver(podUpdateKeyedPod)
	rig.wantToldOnce("after recovering the task pod's replacement without its members")
	if reason := rig.architectNotices(record.WorkspaceTakenNotice)[0].Reason; !strings.Contains(reason, "the volume is still there") {
		t.Errorf("the recovered replacement did not report that the task's kept volume survives: %s", reason)
	}
}

func TestATaskPodsMergedHeadDriftReplacesThatPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, taskRoundRole))
	recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
	entry := api.DaemonAPIWorkspaceMergedHeads()
	rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), made: map[string]sandbox.PodContract{
		podUpdatePod: madeAtContract(podUpdatePod, entry), podUpdateKeyedPod: madeAtContract(podUpdateKeyedPod, entry-1),
	}}
	round := supervise.PodRound(podUpdateKeyedPod)
	rig.tick()
	if c := rig.awaitRound(taskRoundRole, round); !strings.Contains(c.UpdateReasons, "workspace-merged-heads") {
		t.Fatalf("round %s opened for %q, want the task pod's missing merged-head support", c.UpdateRound, c.UpdateReasons)
	}
	rig.awaitAsked(taskRoundRole, round)
	rig.signal(taskRoundRole, "a1b2c3d")
	rig.settleAll()
	rig.tick()
	got := rig.awaitReplacement(1, "of the task pod whose contract lacks merged heads")
	wantKeyedReplacement(t, got[0].Pod, rig.tokens[taskRoundRole], keyedSandboxOf(t))
}

func TestReviewDeliveryUsesItsTaskRoundsSandbox(t *testing.T) {
	t.Parallel()
	const role = claim.Role("critic")
	name := keyedSandboxOf(t)
	rt := &perPodReadsRuntime{Runtime: fake.NewRuntime(), task: name, made: map[string]sandbox.PodContract{
		podUpdatePod: atReviewCommits(podUpdatePod), podUpdateKeyedPod: belowReviewCommits(podUpdateKeyedPod),
	}}
	holds := newReviewRolePods(rt, func() time.Time { return podUpdateStart }, quietLogger())
	token := mustClaimToken(t, podUpdateIssue, role)
	member := supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, Locator: podUpdateLocator(token, podUpdateIssue, podUpdatePod),
		UpdateRound: supervise.PodRound(podUpdateKeyedPod), UpdateSandbox: name}
	if err := holds.waits(member, true, supervise.PendingTaskHold); err == nil {
		t.Fatal("delivery was not held for the task round's pod, which cannot prepare review commits")
	}
	if _, held := holds.held(member.Issue, podUpdateKeyedPod)[token]; !held {
		t.Fatal("delivery did not record its wait on the task round's pod")
	}
	if shared := holds.held(member.Issue, podUpdatePod); len(shared) != 0 {
		t.Errorf("delivery placed holds on the shared pod: %v", shared)
	}
}

type taskPauseRoles struct {
	*fake.Runtime
	name string
}

func (rt *taskPauseRoles) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	return podUpdatePod, runtime.PodLack{Role: true}
}

func (rt *taskPauseRoles) PodLacksOf(issue, name string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	if name == rt.name {
		return podUpdateKeyedPod, runtime.PodLack{}
	}
	return rt.PodLacks(issue, slot, role)
}

func TestATaskRoundKeepsThePauseHoldForARoleItsOwnPodHas(t *testing.T) {
	t.Parallel()
	name := keyedSandboxOf(t)
	rt := &taskPauseRoles{Runtime: fake.NewRuntime(), name: name}
	token := mustClaimToken(t, podUpdateIssue, taskRoundRole)
	member := supervise.Claim{Token: token, Issue: podUpdateIssue, Role: taskRoundRole,
		UpdateRound: supervise.PodRound(podUpdateKeyedPod), UpdateSandbox: name}
	clock := roundClock{holds: podHolds{{RolesOnlySince: podUpdateStart, RolesOnly: []claim.Role{checkerRole}}}}
	s := &supervision{runtime: rt}
	clock = s.clockForPodScope(podUpdateIssue, podScope{keyed: name, claims: []supervise.Claim{member}}, clock)
	if !clock.held() || clock.holds.unused() {
		t.Fatalf("the task round treats its pause hold as unused because the shared pod lacks %s", checkerRole)
	}
}

func TestAnOpenTaskRoundReadsItsContractAfterItsMemberGetsAnotherLocator(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(taskRoundRole))
	recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
	name := keyedSandboxOf(t)
	entry := api.DaemonAPIWorkspaceMergedHeads()
	rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: name, made: map[string]sandbox.PodContract{
		podUpdatePod: madeAtContract(podUpdatePod, entry), podUpdateKeyedPod: madeAtContract(podUpdateKeyedPod, entry-1),
	}}
	member := rig.claimOf(taskRoundRole)
	member.UpdateRound, member.UpdateSandbox = supervise.PodRound(podUpdateKeyedPod), name
	drift := rig.s.groupDrift(rig.ctx, podUpdateIssue, []supervise.Claim{member}, podUpdateKeyedPod, nil)
	if len(drift.reasons) != 1 || drift.reasons[0].Kind != runtime.DriftMergedHeads {
		t.Errorf("the task round sees drift %v, want its pod's missing merged-heads contract, not the newer locator's", drift.reasons)
	}
}

type keyedPodCacheRuntime struct {
	*keyedPodsRuntime
	cold        bool
	confirmCold bool
}

func (r *keyedPodCacheRuntime) IssueRepositoryCacheWait(string, ghrepo.Repository) error {
	return nil
}

func (r *keyedPodCacheRuntime) CheckIssueRepositoryCache(context.Context, string, ghrepo.Repository) error {
	return nil
}

func (r *keyedPodCacheRuntime) IssueRepositoryCacheWaitOf(_, name string, _ ghrepo.Repository) error {
	if name == r.name && r.cold {
		return errors.New("the task replacement's cache is cold")
	}
	return nil
}

func (r *keyedPodCacheRuntime) CheckIssueRepositoryCacheOf(_ context.Context, issue, name string, repo ghrepo.Repository) error {
	if name == r.name && r.confirmCold {
		return errors.New("the task replacement's cache became cold")
	}
	return r.IssueRepositoryCacheWaitOf(issue, name, repo)
}

func TestAPodlessTaskRoundWaitsForItsOwnReplacementCache(t *testing.T) {
	t.Parallel()
	name, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
	member := podUpdateRole{role: taskRoundRole, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased,
		session: true, round: round, roundSandbox: name, reasons: roundBreakingDrift, signalled: true, contract: api.DaemonAPIVersion()}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rt := &keyedPodCacheRuntime{keyedPodsRuntime: &keyedPodsRuntime{Runtime: rig.rt, name: name, current: podUpdateKeyedPod}, cold: true}
	rig.s.runtime = rt
	rig.tick()
	if read, replaced := rt.seen(); len(read) != 0 || len(replaced) != 0 {
		t.Fatalf("while the task cache was cold, the round read %v and replaced %v; want neither", read, replaced)
	}
	rt.cold = false
	rig.tick()
	if read, replaced := rt.seen(); !slices.Equal(read, []string{podUpdateKeyedPod}) || !slices.Equal(replaced, read) {
		t.Fatalf("after the task cache was ready, the round read %v and replaced %v; want only its own pod", read, replaced)
	}
}

func TestAnUnknownRoundDoesNotSelectTheSharedScope(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	scopes := podScopes([]supervise.Claim{{Token: token, Locator: podUpdateLocator(token, podUpdateIssue, podUpdatePod)}})
	if at := scopeOfRound(scopes, supervise.PodRound(podUpdateKeyedPod)); at >= 0 {
		t.Errorf("the unknown task round resolved to scope %d; want no scope", at)
	}
}

func TestATaskRoundLaunchChecksItsOwnCache(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		cold, confirmCold bool
	}{
		{name: "before_the_workspace_read", cold: true},
		{name: "before_the_replacement", confirmCold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
			member := podUpdateRole{role: taskRoundRole, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased,
				session: true, round: round, roundSandbox: name, reasons: roundBreakingDrift, signalled: true, contract: api.DaemonAPIVersion()}
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), member)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rt := &keyedPodCacheRuntime{keyedPodsRuntime: &keyedPodsRuntime{Runtime: rig.rt, name: name, current: podUpdateKeyedPod},
				cold: tc.cold, confirmCold: tc.confirmCold}
			rig.s.runtime = rt
			token := rig.tokens[taskRoundRole]
			ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdateKeyedPod, roundTestRepository)
			if err != nil || ends {
				t.Fatalf("launch with its own cache cold ended the task round = %t, %v; want the pod kept", ends, err)
			}
			reads, _ := rt.seen()
			if (len(reads) != 0) != tc.confirmCold {
				t.Errorf("launch read %v; want a workspace read only if the cache was ready at the first check", reads)
			}
			rt.cold, rt.confirmCold = false, false
			if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdateKeyedPod, roundTestRepository); err != nil || !ends {
				t.Errorf("launch with its own cache ready ended the task round = %t, %v; want replacement", ends, err)
			}
		})
	}
}

func TestBootReadsTheReviewPlanGateOfTheRecordedTaskSandbox(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	rig := newPodUpdateRig(t, readyWorker(critic))
	name := keyedSandboxOf(t)
	rt := &perPodReadsRuntime{Runtime: rig.rt, task: name, made: map[string]sandbox.PodContract{
		podUpdatePod: atReviewCommits(podUpdatePod), podUpdateKeyedPod: belowReviewCommits(podUpdateKeyedPod),
	}}
	rig.s.runtime = rt
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdateKeyedPod)
	_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)
	member := rig.claimOf(critic)
	member.UpdateRound, member.UpdateSandbox = supervise.PodRound(podUpdateKeyedPod), name
	reasons, err := rig.s.bootIssuePodDrift(rig.ctx, rt, podUpdateIssue, []supervise.Claim{member}, member.UpdateRound, podUpdateKeyedPod, nil)
	want, _ := sandboxContracts().ReviewRolesGap(belowReviewCommits(podUpdateKeyedPod), critic)
	if err != nil || !slices.Contains(reasons, want) {
		t.Errorf("boot gate read %v, %v; want the task Sandbox's review-commit gap %v", reasons, err, want)
	}
}

func TestTheClaimRowKeepsItsSandboxFromRoundOpeningToEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, pod string }{{"shared", podUpdatePod}, {"task", podUpdateKeyedPod}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			role, pod := taskRoundRole, tc.pod
			name, round := sandboxOfUpdateRig(t, pod), supervise.PodRound(pod)
			var rig *podUpdateRig
			if pod == podUpdateKeyedPod {
				rig = openTaskRound(t)
			} else {
				rig = newPodUpdateRig(t, readyWorker(role))
				rig.drifts(roundBreakingDrift)
				rig.tick()
				rig.awaitRound(role, round)
			}
			check := func(when string, want string) {
				t.Helper()
				rig.settleAll()
				var stored *string
				if err := rig.pool.QueryRow(rig.ctx, `select update_sandbox from claims where project = $1 and token = $2`,
					podUpdateProject, rig.tokens[role]).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored == nil {
					if want != "" {
						t.Fatalf("%s: claims.update_sandbox = NULL; want %q", when, want)
					}
				} else if want == "" {
					t.Errorf("%s: claims.update_sandbox = %q; want NULL", when, *stored)
				} else if *stored != want {
					t.Errorf("%s: claims.update_sandbox = %q; want %q", when, *stored, want)
				}
			}
			check("after opening", name)
			rig.suspendByOperator(role)
			check("after suspension", name)
			rig = rig.restart()
			check("after restart", name)
			if c := rig.claimOf(role); c.UpdateRound != round || c.UpdateSandbox != name || c.Locator != nil {
				t.Errorf("restored member has round %q, Sandbox %q, and locator %+v; want %q, %q, and no locator",
					c.UpdateRound, c.UpdateSandbox, c.Locator, round, name)
			}
			rig.s.endPodUpdates(podUpdateIssue, []supervise.Claim{rig.claimOf(role)}, round)
			rig.awaitClaim(role, "the recorded round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			check("after ending the round", "")
		})
	}
}
