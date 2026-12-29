package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestProjectReleaseDeletesAMultiRolePodWithoutAWorkerRequest(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true}
	rig := newIdleRigWith(t, idleRigOptions{BeforeBoot: seedReleaseDispatchHistory, reviewedPulls: []string{"pair"}, podLoadSettle: idleRigFastPodLoadSettle},
		idleRigSeed{name: "pair", roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, pull: true, plan: &plan})
	pair := rig.issue("pair")
	rig.launchReleaseFixtureIssues(pair)

	started := rig.startRelease("45s")
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, pair.pod)
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 || !release.FinishedAt.Before(started.BoundAt) {
		t.Fatalf("the pod's line is %+v, want it deleted before the bound without a worker request", line)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		if asks := rig.releaseAsks(pair.key, role); len(asks) != 0 {
			t.Errorf("the %s received %d requests during the release", role, len(asks))
		}
	}
}
