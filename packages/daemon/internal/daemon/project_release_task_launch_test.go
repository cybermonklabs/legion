package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAProjectReleaseCutsShortAClaimLaunchingIntoItsTask(t *testing.T) {
	t.Parallel()
	rig := newIdleRigWith(t, idleRigOptions{
		Clock: supervise.RealClock{}, podLoadSettle: idleRigFastPodLoadSettle, noWakeJitter: true,
		outboxSweep: 40 * time.Millisecond, seededLaunchersOnly: true, unpacedKubeRequests: true,
		configure: func(cfg *config.Config) {
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
			cfg.PodUpdateGrace = 30 * time.Minute
		},
	}, idleRigSeed{name: "launching", roles: []claim.Role{claim.RoleImplementer}, heldBack: true})
	issue := rig.issue("launching")
	token := rig.token(issue)
	idleRigEventually(t, "the pod of "+issue.name+" standing with its claim's launch in flight", func() bool {
		return rig.kube.pod(issue.pod) && rig.claimsByToken()[token].State == string(api.ClaimStarting)
	})
	before := rig.claimsByToken()[token]

	rig.startRelease("5s")
	release, _ := rig.awaitReleaseFinished()

	if line := releaseLine(t, release, issue.pod); line.Outcome != api.ReleaseDeletedUnread || line.Commits != nil ||
		line.Refusal != "" || len(line.Asked) != 0 {
		t.Errorf("the line of the pod of %s is %s, want deleted_unread with no read and nobody asked: its role launcher never connected",
			issue.name, lineJSON(line))
	}
	if line := releaseClaimLine(t, release, token); line.Session != before.Session || line.Ended != api.ReleasedClaimStopped || !line.BootStarts {
		t.Errorf("the release's line of the claim of %s, whose launch into its task it cut short, is %+v, want the session %q, ended project_release, which the boot starts",
			issue.name, line, before.Session)
	}
	state, _, _, marked := rig.storedReleaseClaim(token)
	if state != string(supervise.StateQueued) || !marked {
		t.Errorf("the claim of %s is stored %s with the release mark %t, want it queued with the project release's mark", issue.name, state, marked)
	}
}
