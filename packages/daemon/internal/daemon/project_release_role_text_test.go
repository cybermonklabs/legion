package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The release asks each running role of a pod once, the reviewer's included, with the one text
// supervise.ReleaseTask builds for its round and bound. The pull request lets the reviewer start.
func TestProjectReleaseAsksEachRoleOfAPodOnce(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true, Background: []string{"subagent"}, AnswerRelease: true}
	rig := newIdleRigWith(t, idleRigOptions{reviewedPulls: []string{"pair"}},
		idleRigSeed{name: "pair", roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, pull: true, plan: &plan})
	pair := rig.issue("pair")
	rig.launchAll()

	rig.startRelease("45s")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		rig.finishBackgroundAfterReleaseAsk(pair, role)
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
		// The daemon publishes the text as a JSON string (notify's publish), and the listener
		// relays that payload as it came, so the ask is the text once it is decoded.
		var text string
		if err := json.Unmarshal([]byte(asks[0].Text), &text); err != nil {
			t.Fatalf("decode the release's ask to the %s, %q: %v", role, asks[0].Text, err)
		}
		// release.BoundAt is the bound the daemon built the asks with: the run's bound and the
		// release's GET both read the release's stored row, and the view's JSON keeps every digit.
		if want := supervise.ReleaseTask(projectReleaseRound(release.ID), pair.key, release.BoundAt); text != want {
			t.Errorf("the release's ask to the %s is:\n%s\nwant the release's text:\n%s", role, text, want)
		}
	}
}
