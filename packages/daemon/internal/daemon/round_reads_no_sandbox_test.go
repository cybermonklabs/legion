package daemon

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var roundMetadataCalls = map[string]bool{"PodDrift": true, "IssuePodDrift": true, "IssuePod": true, "PodRepository": true, "Probe": true, "Observe": true}

func (r *podUpdateRig) callsUpTo(from int, replacement string) []string {
	r.t.Helper()
	var methods []string
	for _, call := range r.rt.Calls()[from:] {
		methods = append(methods, call.Method)
		if call.Method == replacement {
			return methods
		}
	}
	r.t.Fatalf("the runtime calls after the round opened are %v, with no %s", methods, replacement)
	return nil
}

func TestAnUpdateRoundReadsNoSandboxBeforeItsReplacement(t *testing.T) {
	t.Parallel()
	readsNoSandbox := func(t *testing.T, methods []string, replacement string, launch ...string) {
		t.Helper()
		for _, method := range methods[:len(methods)-1] {
			if !roundMetadataCalls[method] && !slices.Contains(launch, method) {
				t.Fatalf("the round called the runtime %v up to its %s; %s is neither a read of image, repository, probe or observation metadata nor the launch %v", methods, replacement, method, launch)
			}
		}
	}
	t.Run("a requested round's sweep", func(t *testing.T) {
		t.Parallel()
		roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
		rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]))
		from := len(rig.rt.Calls())
		rig.answerControllersRound(roles...)
		rig.awaitReplacement(1, "of the requested round")
		readsNoSandbox(t, rig.callsUpTo(from, "ReplacePod"), "ReplacePod")
	})
	t.Run("a launch into the round's pod", func(t *testing.T) {
		t.Parallel()
		const launching = claim.RoleTester
		rig := newPodUpdateRig(t, controllers(releasedUnasked(launching)), controllers(answeredThenSuspended(claim.RoleImplementer)))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.intoRoundPod(launching)
		from := len(rig.rt.Calls())
		rig.handle(launching, rig.lookStart(launching))
		rig.awaitClaim(launching, "its launch to record its process", func(c supervise.Claim) bool { return c.Locator != nil })
		readsNoSandbox(t, rig.callsUpTo(from, "ReplaceRoundPodAtLaunch"), "ReplaceRoundPodAtLaunch", "Resume", "Spawn")
	})
}
