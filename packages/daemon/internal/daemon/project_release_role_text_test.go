package daemon

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestProjectReleaseAsksEachRoleOfAPodOnce(t *testing.T) {
	t.Parallel()
	plan := idleRigPlan{TakeTurn: true, Unpushed: &idleRigReadUnpushed{Commits: 1}, AnswerRelease: true}
	rig := newIdleRigWith(t, idleRigOptions{reviewedPulls: []string{"pair"}, podLoadSettle: idleRigFastPodLoadSettle},
		idleRigSeed{name: "pair", roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, pull: true, plan: &plan})
	pair := rig.issue("pair")
	rig.launchAll()

	rig.startRelease("45s")
	release, _ := rig.awaitReleaseFinished()
	line := releaseLine(t, release, pair.pod)
	if line.Outcome != api.ReleaseDeletedLost || len(line.Asked) != 2 {
		t.Fatalf("the pod's line is %+v, want deleted_lost with both roles asked", line)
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
		for _, want := range []string{fmt.Sprintf(`"release:%d"`, release.ID), "ready_for_update", release.BoundAt.UTC().Format(time.RFC3339)} {
			if !strings.Contains(text, want) {
				t.Errorf("the release's ask to the %s does not name %q:\n%s", role, want, text)
			}
		}
	}
}
