package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type podUpdateCacheRuntime struct {
	*fake.Runtime
	ready      map[ghrepo.Repository]bool
	apiRefusal error
}

type podUpdateCacheRoleRuntime struct {
	*podUpdateCacheRuntime
	runtime.IssuePodRoles
}

func (r *podUpdateCacheRuntime) IssueRepositoryCacheWait(_ string, repo ghrepo.Repository) error {
	if !r.ready[repo] {
		return fmt.Errorf("replacement repository cache %s is unavailable", repo)
	}
	return nil
}

func (r *podUpdateCacheRuntime) CheckIssueRepositoryCache(_ context.Context, issue string, repo ghrepo.Repository) error {
	if r.apiRefusal != nil {
		return r.apiRefusal
	}
	return r.IssueRepositoryCacheWait(issue, repo)
}

func TestPodUpdateWaitsForTheReplacementRepositoryCache(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	rig.driftsBy(driftOf(runtime.DriftFloor))
	rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
	oldRepo, newRepo := ghrepo.MustParse(podUpdateRepo), ghrepo.MustParse(podUpdateCorrectedRepo)
	ready := map[ghrepo.Repository]bool{oldRepo: true}
	caches := &podUpdateCacheRuntime{Runtime: rig.rt, ready: ready}
	rig.s.runtime = caches

	rig.sweepsSettled(1)
	if c := rig.claimOf(role); c.UpdateRound != "" {
		t.Fatalf("opened round %s while the replacement repository had no cache; only the old repository's cache was ready", c.UpdateRound)
	}
	ready[newRepo] = false
	rig.sweepsSettled(1)
	rig.wantNoRound("the replacement repository's cache is still cloning")

	ready[newRepo] = true
	rig.tick()
	rig.awaitRound(role, podUpdateRound)
	rig.awaitAsked(role, podUpdateRound)
	rig.signal(role, "")
	rig.awaitClaim(role, "the update round was answered", func(c supervise.Claim) bool {
		return c.UpdateSignalledAt != nil
	})

	ready[newRepo] = false
	rig.clock.advance(podUpdateGrace + time.Minute)
	rig.sweepsSettled(1)
	if got := rig.claimOf(role).UpdateRound; got != podUpdateRound || len(rig.replacements()) != 0 {
		t.Fatalf("while the replacement's cache was cold again, round = %q and replacements = %d; want the same round and no replacement", got, len(rig.replacements()))
	}
	if stalls := rig.stalls(); len(stalls) != 1 || !strings.Contains(stalls[0].Reason, newRepo.String()) {
		t.Fatalf("the stall was logged %+v; want one line naming the unready replacement cache", stalls)
	}

	ready[newRepo] = true
	rig.rt.HoldReplacePod(func() {
		caches.apiRefusal = errors.New("the cache Sandbox is being deleted")
	})
	rig.sweepsSettled(1)
	if got := len(rig.rt.CallsOf("ReplacePodNotDue")); got != 1 {
		t.Fatalf("replacement reached its final cache check %d times without replacing the pod, want once", got)
	}
	if got := rig.claimOf(role).UpdateRound; got != podUpdateRound || len(rig.replacements()) != 0 {
		t.Fatalf("after the cache went cold under the launch turn, round = %q and replacements = %d; want the same round and no replacement", got, len(rig.replacements()))
	}
	rig.rt.HoldReplacePod(nil)
	caches.apiRefusal = nil
	rig.awaitReplacement(1, "when the replacement repository's cache is ready again")
}

func TestALaunchChecksTheCacheOfItsPreparedRepository(t *testing.T) {
	t.Parallel()
	role := claim.RoleTester
	launching := releasedUnasked(role)
	launching.reasons = roundBreakingDrift
	rig := newPodUpdateRig(t, launching)
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.clockAt(podUpdateBound.Add(time.Minute))

	prepared := ghrepo.MustParse(podUpdateRepo)
	current := ghrepo.MustParse(podUpdateCorrectedRepo)
	rig.corrects(current.String(), podUpdateCorrectedBranch)
	caches := &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{current: true}}
	rig.s.runtime = caches
	rig.rt.RoundPodEnds = rig.s.roundPodEndsAtLaunch
	resume := func() string {
		rig.intoRoundPod(role)
		loc, err := rig.rt.Resume(rig.ctx, nil, runtime.SpawnSpec{Claim: rig.tokens[role], Issue: podUpdateIssue, Repository: prepared})
		if err != nil || loc.Sandbox == nil {
			t.Fatalf("Resume = %+v, %v; want a pod", loc, err)
		}
		return loc.Sandbox.PodUID
	}

	if got := resume(); got != podUpdatePod {
		t.Fatalf("Resume ended pod %s while only the record's repository cache was ready; got pod %s", podUpdatePod, got)
	}
	if got := rig.replacementRecords(); got != 0 {
		t.Fatalf("recorded %d replacements while the prepared repository's cache was cold; want none", got)
	}
	caches.ready[prepared] = true
	if got := resume(); got == "" || got == podUpdatePod {
		t.Fatalf("Resume kept pod %q after the prepared repository's cache became ready", got)
	}
	if got := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(got) != 1 || got[0].PodUID != podUpdatePod {
		t.Fatalf("Resume replaced %+v, want the round's pod %s once", got, podUpdatePod)
	}
}

func TestAColdCacheDoesNotHoldARoundThatKeepsItsPod(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	worker := readyWorker(role)
	worker.round, worker.reasons, worker.signalled = podUpdateRound, requestedPodUpdateReasons, true
	rig := newPodUpdateRig(t, worker)
	rig.s.runtime = &podUpdateCacheRuntime{Runtime: rig.rt}
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.sweepsSettled(1)
	if got := rig.claimOf(role).UpdateRound; got != "" || len(rig.replacements()) != 0 {
		t.Fatalf("a cold cache held a round whose workspace read should keep the pod: round = %q, replacements = %d", got, len(rig.replacements()))
	}
}

func TestAnUnreadRepositoryDoesNotSpendTheRoundsLateCacheNotice(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	rig.driftsBy(driftOf(runtime.DriftFloor))
	ready := map[ghrepo.Repository]bool{roundTestRepository: true}
	rig.s.runtime = &podUpdateCacheRuntime{Runtime: rig.rt, ready: ready}
	rig.tick()
	rig.awaitAsked(role, podUpdateRound)
	rig.signal(role, "")
	rig.settleAll()

	readRepository := rig.s.plan.recordedRepository
	rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
		return "", errors.New("the issue record read failed")
	}
	rig.clock.advance(podUpdateGrace + time.Minute)
	rig.sweepsSettled(1)
	if got := rig.claimOf(role).UpdateRound; got != podUpdateRound || len(rig.replacements()) != 0 {
		t.Fatalf("while the repository was unreadable, round = %q and replacements = %d; want the same round and no replacement", got, len(rig.replacements()))
	}
	if got := rig.stalls(); len(got) != 0 {
		t.Fatalf("an unread issue record spent the round's stall: %+v", got)
	}

	rig.s.plan.recordedRepository = readRepository
	ready[roundTestRepository] = false
	rig.sweepsSettled(1)
	if got := rig.stalls(); len(got) != 1 || !strings.Contains(got[0].Reason, podUpdateRepo) {
		t.Fatalf("the stall after reading the record and finding a cold cache = %+v; want one line naming that cache", got)
	}
}

func TestTheCacheOpeningNoticeKeepsItsAgeAcrossALimitedSweep(t *testing.T) {
	t.Parallel()
	role := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	rig.driftsBy(driftOf(runtime.DriftFloor))
	wait := errors.New("the replacement repository cache is failing")
	rig.s.runtime = &stalledOpeningCacheRuntime{podUpdateCacheRuntime: &podUpdateCacheRuntime{Runtime: rig.rt}, wait: wait}
	rig.sweepsSettled(1)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	other := rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.sweepsSettled(1)
	if c := rig.machineClaim(other); c.UpdateRound == "" {
		t.Fatal("the competing issue failed to open its round")
	}
	if got := rig.s.podUpdateRoundsView().WaitingOnMaxOpenRounds; len(got) != 1 || got[0] != podUpdateIssue {
		t.Fatalf("issues held by the limit = %v, want %s alone", got, podUpdateIssue)
	}
	if c := rig.claimOf(role); c.UpdateRound != "" {
		t.Fatalf("the %s records round %q while the cache and then the limit held it back, want none", role, c.UpdateRound)
	}
}

func TestAWaitingStartHearsWhyTheReplacementRepositoryIsUnread(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.runtime = &podUpdateCacheRoleRuntime{
		podUpdateCacheRuntime: &podUpdateCacheRuntime{Runtime: rig.rt},
		IssuePodRoles:         rig.s.runtime.(runtime.IssuePodRoles),
	}
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
		return "", errors.New("the repository record cannot be read")
	}
	rig.sweepsSettled(2)
	rig.noRoundOver("while the replacement repository is unread", claim.RoleImplementer)
	rig.wantOpeningWait(repositoryUnreadOpeningLine, "error", "the repository record cannot be read")
	if waits := loggedMessages(t, rig.logs.String(), cacheOpeningWaitLine); len(waits) != 0 {
		t.Fatalf("the sweeps logged a cache wait %+v, want the repository read named, not a cache check", waits)
	}
}

func TestBreakingDriftWaitsForARepositoryAndTellsTheControllerWithoutAWaitingRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		repository string
		readErr    error
		want       string
	}{
		{name: "the read fails", readErr: errors.New("the issue record is unavailable"), want: "the issue record is unavailable"},
		{name: "the repository is invalid", repository: "invalid-repository", want: "invalid-repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			rig.driftsBy(driftOf(runtime.DriftFloor))
			rig.s.runtime = &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
			rig.s.plan.recordedRepository = func(context.Context, string) (string, error) {
				return tc.repository, tc.readErr
			}
			rig.sweepsSettled(1)
			rig.clock.advance(podUpdateGrace)
			rig.sweepsSettled(2)
			rig.wantNoRound("while the replacement repository is unread")
			rig.wantOpeningWait(repositoryUnreadOpeningLine, "error", tc.want)
			if waits := loggedMessages(t, rig.logs.String(), cacheOpeningWaitLine); len(waits) != 0 {
				t.Fatalf("the sweeps logged a cache wait %+v, want the failed repository read named, not the cache", waits)
			}
		})
	}
}
