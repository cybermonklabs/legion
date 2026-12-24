package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestProjectReleaseAsksEachRoleOfAPodOnce(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true, Background: []string{"subagent"}, AnswerRelease: true}
	rig := newIdleRigWith(t, idleRigOptions{reviewedPulls: []string{"pair"}, podLoadSettle: idleRigFastPodLoadSettle},
		idleRigSeed{name: "pair", roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, pull: true, plan: &plan})
	pair := rig.issue("pair")
	rig.launchAll()

	started := rig.startRelease("45s")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		rig.finishBackgroundAfterReleaseAsk(pair, role, started.ID)
	}
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, pair.pod)
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 2 {
		t.Fatalf("the pod's line is %+v, want deleted with both roles asked", line)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		asks := rig.releaseAsks(pair.key, role)
		if len(asks) != 1 {
			t.Fatalf("the %s was asked %d times, want once; its messages: %+v", role, len(asks),
				rig.agents.role(pair.key, string(role)).Messages)
		}
		var text string
		if err := json.Unmarshal([]byte(asks[0].Text), &text); err != nil {
			t.Fatalf("decode the release's ask to the %s, %q: %v", role, asks[0].Text, err)
		}
		if want := supervise.ReleaseTask(projectReleaseRound(release.ID), pair.key, release.BoundAt); text != want {
			t.Errorf("the release's ask to the %s is:\n%s\nwant the release's text:\n%s", role, text, want)
		}
	}
}
