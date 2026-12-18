package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The doors an agent opens: a status an agent writes in Dispatch on a merged child whose
// close waits. The owning architect's done on such a child is set back and judged (D16 door 7), and
// so is a session's done where the session holds a claim of the child's tree. The owning
// architect's backlog or icebox (owningArchitectsMove asks closesByChecks of a done alone), and
// any status of a session that holds no claim of the tree (sessionStatusWrite asks
// record.TreeRunning, which answers false for every child), are taken as a person's move: the child
// leaves the workflow (leave, endTaskWithLeave), standing at done with no judge, and a done is
// written up as "A person closed" it (personClosedPast). Each case asserts what the guarantee asks,
// that the child still stands in verifying, so each fails while the door stands open.
func TestNoAgentsStatusEndsTheCloseWaitOfAMergedChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session string
	}{
		{name: "the owning architect's backlog", status: "backlog", session: "session-architect"},
		{name: "the owning architect's icebox", status: "icebox", session: "session-architect"},
		{name: "a done by a session that holds no claim of the tree", status: record.DoneStatus, session: "session-outside"},
		{name: "a backlog by a session that holds no claim of the tree", status: "backlog", session: "session-outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Merging, "retro")
			seedArchitectClaim(t, rig.pool, waitRoot)
			rig.mergeChild()
			rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
			kind := "issue.updated"
			if tc.status == record.DoneStatus {
				kind = "issue.closed"
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session})
			if got := rig.issue(waitChild); got.Phase != phase.Verifying {
				t.Fatalf("%s stands at %s after %s's %s while its close waits for c-child, want verifying: an agent's status ended the wait with no judge",
					waitChild, got.Phase, tc.session, tc.status)
			}
			notClosedByItself(t, rig, waitChild)
		})
	}
}
