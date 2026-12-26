package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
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

type perPodReadsRuntime struct {
	*fake.Runtime
	task      string
	made      map[string]sandbox.PodContract
	kept      map[string]bool
	cold      map[string]bool
	drift     map[string]runtime.DriftReasons
	slots     map[string]runtime.DriftReasons
	lacks     map[claim.Role]string
	namedActs bool
}

func (r *perPodReadsRuntime) resolved(name string) string {
	switch name {
	case "", sharedSandboxOfUpdateRig():
		return podUpdatePod
	case r.task:
		return podUpdateKeyedPod
	default:
		return ""
	}
}

func sharedSandboxOfUpdateRig() string {
	return podUpdateLocator("", podUpdateIssue, podUpdatePod).Sandbox.Name
}

func sandboxOfUpdateRig(t *testing.T, pod string) string {
	t.Helper()
	if pod == podUpdateKeyedPod {
		return keyedSandboxOf(t)
	}
	return sharedSandboxOfUpdateRig()
}

func (r *perPodReadsRuntime) PodLacksMergedHeads(issue string) (string, bool) {
	return r.PodLacksMergedHeadsOf(issue, "")
}

func (r *perPodReadsRuntime) PodLacksMergedHeadsOf(_, name string) (string, bool) {
	pod := r.resolved(name)
	made, read := r.made[pod]
	if !read || !sandboxContracts().BelowMergedHeads(made) {
		return "", false
	}
	return pod, true
}

func (r *perPodReadsRuntime) PodLacksReviewCommits(issue string, role claim.Role) (string, runtime.DriftReason, bool) {
	return r.PodLacksReviewCommitsOf(issue, "", role)
}

func (r *perPodReadsRuntime) PodLacksReviewCommitsOf(_, name string, role claim.Role) (string, runtime.DriftReason, bool) {
	pod := r.resolved(name)
	made, read := r.made[pod]
	if !read {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := sandboxContracts().ReviewRolesGap(made, role)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return pod, reason, true
}

func (r *perPodReadsRuntime) IssueKeepsVolume(issue string, since time.Time) bool {
	return r.IssueKeepsVolumeOf(issue, "", since)
}

func (r *perPodReadsRuntime) IssueKeepsVolumeOf(_, sandbox string, _ time.Time) bool {
	return r.kept[sandbox]
}

func (r *perPodReadsRuntime) IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error {
	return r.IssueRepositoryCacheWaitOf(issue, "", repo)
}

func (r *perPodReadsRuntime) IssueRepositoryCacheWaitOf(_, name string, repo ghrepo.Repository) error {
	if pod := r.resolved(name); r.cold[pod] {
		return fmt.Errorf("pod %s needs a new clone, and the repository cache of %s is not ready", pod, repo)
	}
	return nil
}

func (r *perPodReadsRuntime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	return r.CheckIssueRepositoryCacheOf(ctx, issue, "", repo)
}

func (r *perPodReadsRuntime) CheckIssueRepositoryCacheOf(_ context.Context, issue, name string, repo ghrepo.Repository) error {
	return r.IssueRepositoryCacheWaitOf(issue, name, repo)
}

func (r *perPodReadsRuntime) IssuePodDrift(ctx context.Context, issue, name, pod string, roles []claim.Role) (runtime.DriftReasons, error) {
	if r.drift == nil {
		return r.Runtime.IssuePodDrift(ctx, issue, name, pod, roles)
	}
	if live := r.resolved(name); live == "" || live != pod {
		return nil, runtime.ErrPodGone
	}
	return r.drift[pod], nil
}

func (r *perPodReadsRuntime) PodDrift(ctx context.Context, known runtime.Known) (runtime.DriftReasons, error) {
	if r.drift == nil || known.Locator == nil || known.Locator.Sandbox == nil {
		return r.Runtime.PodDrift(ctx, known)
	}
	loc := known.Locator.Sandbox
	return r.IssuePodDrift(ctx, "", loc.Name, loc.PodUID, nil)
}

func (r *perPodReadsRuntime) PodSlotsDrift(_ context.Context, _, name, pod string) (runtime.DriftReasons, error) {
	if live := r.resolved(name); live != "" && live == pod {
		return r.slots[pod], nil
	}
	return nil, nil
}

func (r *perPodReadsRuntime) PodLacksOf(_, name string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	pod := r.resolved(name)
	if pod == "" {
		return "", runtime.PodLack{}
	}
	return pod, runtime.PodLacks(func(role claim.Role) bool { return r.lacks[role] == pod }, slot, role)
}

func (r *perPodReadsRuntime) ReadAct(ctx context.Context, issue, name string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if !r.namedActs || name == "" {
		return r.Runtime.ReadAct(ctx, issue, name, act, decide)
	}
	return r.readNamedPodAct(ctx, name, act, decide)
}

func (r *perPodReadsRuntime) ReadSharedAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if !r.namedActs {
		return r.Runtime.ReadSharedAct(ctx, issue, act, decide)
	}
	return r.readNamedPodAct(ctx, "", act, decide)
}

func (r *perPodReadsRuntime) readNamedPodAct(ctx context.Context, name string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if act.Takes != runtime.TakesPod {
		return fmt.Errorf("the read rig only models pod acts, not %q", act.Takes)
	}
	if r.resolved(name) == act.Target {
		return decide(ctx, runtime.ActNotMade)
	}
	return decide(ctx, runtime.ActMade)
}

var sharedAndTaskPods = []string{podUpdatePod, podUpdateKeyedPod}

var podsThatDiffer = []struct{ name, odd string }{
	{"the task pod differs from the shared pod", podUpdateKeyedPod},
	{"the shared pod differs from the task pod", podUpdatePod},
}

func madeAtContract(pod string, contract int) sandbox.PodContract {
	return sandbox.PodContract{Pod: pod, Recorded: strconv.Itoa(contract), Present: true}
}

func TestARoundReadsMergedHeadSupportFromItsOwnPod(t *testing.T) {
	t.Parallel()
	entry := api.DaemonAPIWorkspaceMergedHeads()
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
			made := map[string]sandbox.PodContract{}
			for _, pod := range sharedAndTaskPods {
				made[pod] = madeAtContract(pod, entry)
			}
			made[tc.odd] = madeAtContract(tc.odd, entry-1)
			rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), made: made}
			for _, pod := range sharedAndTaskPods {
				reasons, err := rig.s.mergedHeadsDrift(rig.ctx, podUpdateIssue, sandboxOfUpdateRig(t, pod), pod)
				if err != nil {
					t.Fatalf("the merged-heads drift of the round over pod %s: %v", pod, err)
				}
				lacks := pod == tc.odd
				named := len(reasons) == 1 && reasons[0].Kind == runtime.DriftMergedHeads && strings.Contains(reasons[0].Text, pod)
				if named != lacks || (!lacks && len(reasons) != 0) {
					t.Errorf("the round over pod %s reads merged-head drift %+v; want it only where that pod was made below the entry (%s)", pod, reasons, tc.odd)
				}
			}
		})
	}
}

func TestARoundReadsReviewCommitSupportFromItsOwnPod(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			made := map[string]sandbox.PodContract{}
			for _, pod := range sharedAndTaskPods {
				made[pod] = atReviewCommits(pod)
			}
			made[tc.odd] = belowReviewCommits(tc.odd)
			rt := &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), made: made}
			rig.s.runtime = rt
			_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)
			for _, pod := range sharedAndTaskPods {
				roles := []claim.Role{critic}
				plans := rig.s.readPodPlanRolesOf(rig.ctx, podUpdateIssue, sandboxOfUpdateRig(t, pod), pod, nil, roles)
				reasons := reviewCommitsDrift(rt, podUpdateIssue, pod, roles, plans)
				lacks := pod == tc.odd
				if named := len(reasons) == 1 && reasons[0].Kind == runtime.DriftRoles; named != lacks || (!lacks && len(reasons) != 0) {
					t.Errorf("the round over pod %s reads review-commit drift %+v; want it only where that pod cannot prepare review commits (%s)", pod, reasons, tc.odd)
				}
			}
		})
	}
}

func TestARoundReadsTheKeptVolumeOfItsMembersSandbox(t *testing.T) {
	t.Parallel()
	opened := podUpdateStart
	keyed := keyedSandboxOf(t)
	for _, tc := range []struct{ name, kept string }{
		{"only the task's Sandbox keeps its volume", keyed},
		{"only the shared Sandbox keeps its volume, and the task's Sandbox is gone", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &supervision{log: quietLogger(), runtime: &perPodReadsRuntime{Runtime: fake.NewRuntime(), kept: map[string]bool{tc.kept: true}}}
			for _, over := range []struct{ sandbox, pod string }{{"", podUpdatePod}, {keyed, podUpdateKeyedPod}} {
				round := supervise.PodRound(over.pod)
				token := mustClaimToken(t, podUpdateIssue, claim.RoleReviewer)
				member := podUpdateLocator(token, podUpdateIssue, over.pod)
				if over.sandbox != "" {
					member.Sandbox.Name = over.sandbox
				}
				group := []supervise.Claim{{Token: token, Issue: podUpdateIssue, Locator: member, UpdateRound: round, UpdateSandbox: over.sandbox, UpdateOpenedAt: &opened}}
				if kept := s.roundKeptVolume(podUpdateIssue, group, round); kept != (over.sandbox == tc.kept) {
					t.Errorf("the round over pod %s of Sandbox %q reads its disk as a kept volume = %t; want true only for the Sandbox that keeps its volume (%q)", over.pod, over.sandbox, kept, tc.kept)
				}
			}
		})
	}
}

func TestARoundWaitsForTheRepositoryCacheByItsOwnPodsCheckout(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse(podUpdateRepo)
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &supervision{log: quietLogger(), runtime: &perPodReadsRuntime{Runtime: fake.NewRuntime(), task: keyedSandboxOf(t), cold: map[string]bool{tc.odd: true}}}
			for _, pod := range sharedAndTaskPods {
				for _, confirm := range []bool{false, true} {
					wait, unread := s.podUpdateCacheWait(context.Background(), podUpdateIssue, sandboxOfUpdateRig(t, pod), repo, confirm)
					if unread != nil || (wait != nil) != (pod == tc.odd) {
						t.Errorf("the round over pod %s (confirm %t) waits for the cache with %v, %v; want a wait only for the pod that needs a new clone (%s)", pod, confirm, wait, unread, tc.odd)
					}
				}
			}
		})
	}
}

func TestATaskPodsRoundWaitsForTheCacheItsOwnReplacementNeeds(t *testing.T) {
	t.Parallel()
	keyedRound := supervise.PodRound(podUpdateKeyedPod)
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, claim.RoleReviewer))
			cold := map[string]bool{tc.odd: true}
			rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), cold: cold}
			rig.rt.ScriptPodDrift(rig.tokens[claim.RoleReviewer], breaking(podUpdateDrift)...)

			rig.sweepsSettled(3)
			if tc.odd == podUpdateKeyedPod {
				rig.wantNoRound("three sweeps while the task pod's replacement waits for its repository cache")
				delete(cold, podUpdateKeyedPod)
				rig.tick()
			}
			rig.awaitRound(claim.RoleReviewer, keyedRound)
			cold[podUpdateKeyedPod] = true
			rig.awaitAsked(claim.RoleReviewer, keyedRound)
			rig.signal(claim.RoleReviewer, "a1b2c3d")
			rig.settleAll()
			rig.tick()
			rig.settleAll()
			if replaced := rig.replacements(); len(replaced) != 0 {
				t.Fatalf("the open task round replaced its pod while its own cache was cold: %+v", replaced)
			}
			delete(cold, podUpdateKeyedPod)
			rig.tick()
			replaced := rig.awaitReplacement(1, "of the task pod, whose own replacement's cache is ready")
			wantKeyedReplacement(t, replaced[0].Pod, rig.tokens[claim.RoleReviewer], keyedSandboxOf(t))
		})
	}
}

func TestATaskPodsRoundReadsTheReviewCommitGateOfItsOwnPod(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, critic))
			made := map[string]sandbox.PodContract{}
			for _, pod := range sharedAndTaskPods {
				made[pod] = atReviewCommits(pod)
			}
			made[tc.odd] = belowReviewCommits(tc.odd)
			rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: keyedSandboxOf(t), made: made}
			_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)

			if tc.odd != podUpdateKeyedPod {
				rig.sweepsSettled(3)
				rig.wantNoRound("three sweeps while only the shared pod, which runs no review role, lacks review commits")
				return
			}
			reason, _ := sandboxContracts().ReviewRolesGap(belowReviewCommits(podUpdateKeyedPod), critic)
			rig.tick()
			if c := rig.awaitRound(critic, supervise.PodRound(podUpdateKeyedPod)); c.UpdateReasons != reason.Text {
				t.Errorf("the task pod's round records %q, want its own review-commit gap %q", c.UpdateReasons, reason.Text)
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
				t.Errorf("the shared implementer records round %q, want none", c.UpdateRound)
			}
		})
	}
}

func TestAnOpenTaskRoundSweepsOnlyItsOwnPodsLiveDrift(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), keyedWorker(t, taskRoundRole))
	name, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
	task, shared := rig.claimOf(taskRoundRole), rig.claimOf(claim.RoleImplementer)
	for _, member := range []*supervise.Claim{&task, &shared} {
		member.UpdateRound, member.UpdateSandbox = round, name
	}
	want := driftOf(runtime.DriftImage)
	rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: name, drift: map[string]runtime.DriftReasons{
		podUpdateKeyedPod: {want}, podUpdatePod: {driftOf(runtime.DriftAccount)},
	}}
	got := rig.s.groupDrift(rig.ctx, podUpdateIssue, []supervise.Claim{shared, task}, podUpdateKeyedPod, nil)
	if got.reading != podRead || !slices.Equal(got.reasons, runtime.DriftReasons{want}) {
		t.Errorf("the task round's live drift = %v; want only %q, not drift from its member's newer shared pod", got.reasons, want.Text)
	}
}

func TestASweepReadsSlotDriftFromTheRecordedTaskSandbox(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(taskRoundRole))
	name, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
	member := rig.claimOf(taskRoundRole)
	member.UpdateRound, member.UpdateSandbox = round, name
	want := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "the task pod lacks the plan's implementer-2 slot"}
	rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, task: name, slots: map[string]runtime.DriftReasons{podUpdateKeyedPod: {want}}}
	got := rig.s.groupDrift(rig.ctx, podUpdateIssue, []supervise.Claim{member}, podUpdateKeyedPod, nil)
	if got.reading != podRead || !slices.Contains(got.reasons, want) {
		t.Errorf("the task round's sweep found slot drift %v; want %q", got.reasons, want.Text)
	}
}

func TestBootReadsDriftFromTheRecordedTaskSandbox(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(taskRoundRole))
	name, round := keyedSandboxOf(t), supervise.PodRound(podUpdateKeyedPod)
	member := rig.claimOf(taskRoundRole)
	member.UpdateRound, member.UpdateSandbox = round, name
	config := driftOf(runtime.DriftImage)
	slot := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "the task pod lacks the plan's implementer-2 slot"}
	entry := api.DaemonAPIWorkspaceMergedHeads()
	rt := &perPodReadsRuntime{
		Runtime: rig.rt, task: name,
		drift: map[string]runtime.DriftReasons{podUpdateKeyedPod: {config}},
		slots: map[string]runtime.DriftReasons{podUpdateKeyedPod: {slot}},
		made: map[string]sandbox.PodContract{
			podUpdatePod: madeAtContract(podUpdatePod, entry), podUpdateKeyedPod: madeAtContract(podUpdateKeyedPod, entry-1),
		},
		lacks: map[claim.Role]string{checkerRole: podUpdateKeyedPod},
	}
	rig.s.runtime = rt
	recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
	waiting := []record.WaitingStart{{Role: checkerRole, Slot: claim.Agent(checkerRole), Since: podUpdateStart}}
	got, err := rig.s.bootIssuePodDrift(rig.ctx, rt, podUpdateIssue, []supervise.Claim{member}, round, podUpdateKeyedPod, waiting)
	for _, tc := range []struct {
		source string
		want   runtime.DriftReason
	}{
		{"configuration", config},
		{"slots", slot},
		{"merged_heads", runtime.DriftReason{Kind: runtime.DriftMergedHeads, Text: mergedHeadsReason(podUpdateKeyedPod, 1)}},
		{"waiting_role", runtime.DriftReason{Kind: runtime.DriftRoles, Text: "start of checker waits for pod " + podUpdateKeyedPod + ", built without checker"}},
	} {
		t.Run(tc.source, func(t *testing.T) {
			if err != nil || !slices.Contains(got, tc.want) {
				t.Errorf("boot found %s drift %v, %v; want %q from the recorded task Sandbox", tc.source, got, err, tc.want.Text)
			}
		})
	}
}

func TestATaskPodsStartReadsTheSlotItsOwnPodLacks(t *testing.T) {
	t.Parallel()
	name := keyedSandboxOf(t)
	rt := &perPodReadsRuntime{Runtime: fake.NewRuntime(), task: name, lacks: map[claim.Role]string{checkerRole: podUpdateKeyedPod}}
	want := runtime.PodLack{Role: true}
	if got := startPodLack(rt, podUpdateIssue, podUpdateKeyedPod, claim.Agent(checkerRole), checkerRole, podPlanRoles{sandbox: name}); got != want {
		t.Errorf("the start in the task Sandbox reads %+v; want the role missing from that pod", got)
	}
	if got := startPodLack(rt, podUpdateIssue, podUpdatePod, claim.Agent(checkerRole), checkerRole, podPlanRoles{sandbox: sharedSandboxOfUpdateRig()}); got.Any() {
		t.Errorf("the start in the shared Sandbox reads %+v; want no missing role there", got)
	}
}
