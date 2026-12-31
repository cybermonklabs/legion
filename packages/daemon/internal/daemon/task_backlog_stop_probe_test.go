package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestBacklogStopProbeRootThatHadAParentInTheGap(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"control: backlog alone", "control: a retitle in the gap", "a parent gained and lost in the gap"} {
		for _, route := range []string{"give-up", "delivered backlog, gap before it", "roster"} {
			for _, key := range []string{backlogStopRoot, backlogStopChild} {
				view, actor := backlogStopPath(t, step+"/"+route, key, true, func(t *testing.T, rig *backlogStopRig) {
					withBacklogStopChild(t, rig)
					switch step {
					case "control: a retitle in the gap":
						rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Title = "Retitled" })
					case "a parent gained and lost in the gap":
						over := backlogStopWaiting
						rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Parent = &over })
						rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Parent = nil })
					}
					fact := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
					switch route {
					case "give-up":
						rig.giveUp(t, backlogStopRoot)
					case "roster":
						rig.rosterRead(t)
					default:
						rig.receive(t, fact)
					}
					rig.pass(t)
					rig.pass(t)
				})
				t.Logf("PROBE2 %s | %s | %s phase=%s own=%q stoppedBy=%q actor=%q slot=%t seq=%d", step, route, key, view.Phase, view.OwnState, view.StoppedBy, actor, view.Slot, view.LastDispatchSeq)
			}
		}
	}
}
