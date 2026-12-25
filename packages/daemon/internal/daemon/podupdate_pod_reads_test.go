package daemon

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type perPodReadsRuntime struct {
	*fake.Runtime
	shared string
	made   map[string]sandbox.PodContract
	kept   map[string]bool
	cold   map[string]bool
}

func (r *perPodReadsRuntime) PodLacksMergedHeads(issue string) (string, bool) {
	return r.PodLacksMergedHeadsOf(issue, r.shared)
}

func (r *perPodReadsRuntime) PodLacksMergedHeadsOf(_, pod string) (string, bool) {
	made, read := r.made[pod]
	if !read || !sandboxContracts().BelowMergedHeads(made) {
		return "", false
	}
	return pod, true
}

func (r *perPodReadsRuntime) PodLacksReviewCommits(issue string, role claim.Role) (string, runtime.DriftReason, bool) {
	return r.PodLacksReviewCommitsOf(issue, r.shared, role)
}

func (r *perPodReadsRuntime) PodLacksReviewCommitsOf(_, pod string, role claim.Role) (string, runtime.DriftReason, bool) {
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
	return r.IssueKeepsVolumeOf(issue, r.shared, since)
}

func (r *perPodReadsRuntime) IssueKeepsVolumeOf(_, pod string, _ time.Time) bool {
	return r.kept[pod]
}

func (r *perPodReadsRuntime) IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error {
	return r.IssueRepositoryCacheWaitOf(issue, r.shared, repo)
}

func (r *perPodReadsRuntime) IssueRepositoryCacheWaitOf(_, pod string, repo ghrepo.Repository) error {
	if r.cold[pod] {
		return fmt.Errorf("pod %s needs a new clone, and the repository cache of %s is not ready", pod, repo)
	}
	return nil
}

func (r *perPodReadsRuntime) CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error {
	return r.CheckIssueRepositoryCacheOf(ctx, issue, r.shared, repo)
}

func (r *perPodReadsRuntime) CheckIssueRepositoryCacheOf(_ context.Context, issue, pod string, repo ghrepo.Repository) error {
	return r.IssueRepositoryCacheWaitOf(issue, pod, repo)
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
			rig.s.runtime = &perPodReadsRuntime{Runtime: rig.rt, shared: podUpdatePod, made: made}
			for _, pod := range sharedAndTaskPods {
				reasons, err := rig.s.mergedHeadsDrift(rig.ctx, podUpdateIssue, pod)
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
			rt := &perPodReadsRuntime{Runtime: rig.rt, shared: podUpdatePod, made: made}
			rig.s.runtime = rt
			_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)
			for _, pod := range sharedAndTaskPods {
				roles := []claim.Role{critic}
				reasons := reviewCommitsDrift(rt, podUpdateIssue, pod, roles, rig.s.readPodPlanRolesOf(rig.ctx, podUpdateIssue, pod, nil, roles))
				lacks := pod == tc.odd
				if named := len(reasons) == 1 && reasons[0].Kind == runtime.DriftRoles; named != lacks || (!lacks && len(reasons) != 0) {
					t.Errorf("the round over pod %s reads review-commit drift %+v; want it only where that pod cannot prepare review commits (%s)", pod, reasons, tc.odd)
				}
			}
		})
	}
}

func TestARoundReadsTheKeptVolumeOfItsOwnPod(t *testing.T) {
	t.Parallel()
	opened := podUpdateStart
	for _, tc := range podsThatDiffer {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &supervision{log: quietLogger(), runtime: &perPodReadsRuntime{Runtime: fake.NewRuntime(), shared: podUpdatePod, kept: map[string]bool{tc.odd: true}}}
			for _, pod := range sharedAndTaskPods {
				round := supervise.PodRound(pod)
				group := []supervise.Claim{{Issue: podUpdateIssue, UpdateRound: round, UpdateOpenedAt: &opened}}
				if kept := s.roundKeptVolume(podUpdateIssue, group, round); kept != (pod == tc.odd) {
					t.Errorf("the round over pod %s reads its disk as a kept volume = %t; want true only for the pod whose volume is kept (%s)", pod, kept, tc.odd)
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
			s := &supervision{log: quietLogger(), runtime: &perPodReadsRuntime{Runtime: fake.NewRuntime(), shared: podUpdatePod, cold: map[string]bool{tc.odd: true}}}
			for _, pod := range sharedAndTaskPods {
				for _, confirm := range []bool{false, true} {
					wait, unread := s.podUpdateCacheWait(context.Background(), podUpdateIssue, pod, repo, confirm)
					if unread != nil || (wait != nil) != (pod == tc.odd) {
						t.Errorf("the round over pod %s (confirm %t) waits for the cache with %v, %v; want a wait only for the pod that needs a new clone (%s)", pod, confirm, wait, unread, tc.odd)
					}
				}
			}
		})
	}
}
