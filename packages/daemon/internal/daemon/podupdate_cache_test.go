package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	if records, refused := rig.replacementRecords(), len(rig.notDue()); records != 0 || refused != 0 {
		t.Fatalf("with a cold cache, replacement records = %d and final cache checks = %d; want neither", records, refused)
	}
	if notices := rig.architectNotices(); len(notices) != 1 || !strings.Contains(notices[0], newRepo.String()) {
		t.Fatalf("late-round notices to the issue's architect = %q; want one naming the unready replacement cache", notices)
	}
	rig.wantNoControllerNotice("the late round")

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
	if got := rig.architectNotices(); len(got) != 0 {
		t.Fatalf("an unread issue record consumed the round's late notice: %q", got)
	}

	rig.s.plan.recordedRepository = readRepository
	ready[roundTestRepository] = false
	rig.sweepsSettled(1)
	if got := rig.architectNotices(); len(got) != 1 || !strings.Contains(got[0], podUpdateRepo) {
		t.Fatalf("late notices to the issue's architect after reading the record and finding a cold cache = %q; want one naming that cache", got)
	}
	rig.wantNoControllerNotice("the late round")
}

const repositoryUnreadLine = "supervise: no update round opens while the replacement's repository is unread"

func TestAnUnreadReplacementRepositoryIsLoggedAndToldToNobody(t *testing.T) {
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
	lines := loggedMessages(t, rig.logs.String(), repositoryUnreadLine)
	if len(lines) == 0 {
		t.Fatalf("the sweeps logged no line of the unread repository; logs:\n%s", rig.logs.String())
	}
	if line := lines[0]; line["issue"] != podUpdateIssue || line["round"] != podUpdateRound ||
		!strings.Contains(fmt.Sprint(line["error"]), "the repository record cannot be read") {
		t.Errorf("the line is %+v, want it to name %s, the round %s and the failed read", line, podUpdateIssue, podUpdateRound)
	}
	rig.wantPodWaitToldNothing("two sweeps with the repository unread")
}

func TestBreakingDriftWaitsForAnUnreadRepositoryAndLogsWhy(t *testing.T) {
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
			lines := loggedMessages(t, rig.logs.String(), repositoryUnreadLine)
			if len(lines) == 0 {
				t.Fatalf("the sweeps logged no line of the unread repository; logs:\n%s", rig.logs.String())
			}
			if line := lines[len(lines)-1]; line["pod"] != podUpdatePod || !strings.Contains(fmt.Sprint(line["error"]), tc.want) {
				t.Errorf("the line is %+v, want it to name the pod %s and the failed read %q", line, podUpdatePod, tc.want)
			}
			rig.wantNoControllerNotice("the sweeps with the repository unread")
		})
	}
}
