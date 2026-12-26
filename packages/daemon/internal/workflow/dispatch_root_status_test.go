package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestDirectDispatchControllerParkOfRunningRootStands(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.observe(intake.DispatchIssue{
		Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
		ActorSession: "session-controller", StatusChanged: true,
	})
	if got := rig.issue(waitRoot).Status; got != "backlog" {
		t.Errorf("root status after the controller parks it in Dispatch = %s, want backlog", got)
	}
	if got := rig.reassertions(waitRoot, "in_progress"); got != 0 {
		t.Errorf("daemon writes setting the root back to in_progress = %d, want none", got)
	}
}
