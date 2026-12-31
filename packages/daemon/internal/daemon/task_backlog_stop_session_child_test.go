package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A session's backlog of a running root ends the work of the root's child as a person's backlog does
// (R36: the stop covers the local teams on all open descendants, and only the removal of the label is
// kept to a person or the controller; R35: a stop under R36 ends the child's local work). The workflow
// ended the descendants' work only where a person or the controller moved the issue (leaveHolding), so a
// session's backlog marked the child stopped and left it at work. The backlog reaches the daemon as its
// delivered event, through the give-up's read or through the gap's roster read, and each stop keeps the
// mover that made it.
func TestBacklogStopASessionsBacklogOfARootEndsItsChildsWorkAsAPersonsDoes(t *testing.T) {
	t.Parallel()
	routes := []struct {
		name string
		take func(t *testing.T, rig *backlogStopRig, backlog intake.DispatchIssue)
	}{
		{name: "the delivered backlog", take: func(t *testing.T, rig *backlogStopRig, backlog intake.DispatchIssue) {
			rig.receive(t, backlog)
		}},
		{name: "the give-up's read", take: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
			rig.giveUp(t, backlogStopRoot)
		}},
		{name: "the gap's roster read", take: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
			rig.rosterRead(t)
		}},
	}
	keys := []string{backlogStopRoot, backlogStopChild}
	for _, route := range routes {
		for _, people := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/the workflow names who set the status %t", route.name, people), func(t *testing.T) {
				t.Parallel()
				type end struct {
					views  map[string]backlogStopView
					actors map[string]string
				}
				backlog := func(name string, by dispatch.Actor) end {
					t.Helper()
					got := end{views: map[string]backlogStopView{}, actors: map[string]string{}}
					if !t.Run(name, func(t *testing.T) {
						rig := newBacklogStopRig(t, people)
						withBacklogStopChild(t, rig)
						route.take(t, rig, rig.client.move(t, backlogStopRoot, "status", by, backlogStopTo("backlog")))
						rig.pass(t)
						for _, key := range keys {
							got.views[key] = backlogStopViewOf(t, rig.w.pool, key)
							if got.views[key].StoppedBy != "" {
								got.actors[key] = backlogStopActor(t, rig.w.pool, key)
							}
						}
					}) {
						t.FailNow()
					}
					return got
				}
				want := backlog("the control, a person's backlog", backlogStopPerson)
				for _, key := range keys {
					if view := want.views[key]; view.StoppedBy != backlogStopRoot || view.Phase == phase.Implementing {
						t.Fatalf("after a person's backlog of %s, %s is at %+v, want it stopped by %s and out of implementing: the control cannot fail",
							backlogStopRoot, key, view, backlogStopRoot)
					}
				}
				got := backlog("a session's backlog", backlogStopSession)
				for _, key := range keys {
					if got.views[key] != want.views[key] {
						t.Errorf("after a session's backlog of %s, %s is at %+v, want it as a person's backlog leaves it, %+v",
							backlogStopRoot, key, got.views[key], want.views[key])
					}
					person, session := backlogStopPerson.Kind+":"+backlogStopPerson.ID, backlogStopSession.Kind+":"+backlogStopSession.ID
					if want.actors[key] != person || got.actors[key] != session {
						t.Errorf("the stops of %s keep the actors %q (person) and %q (session), want each its mover, %q and %q",
							key, want.actors[key], got.actors[key], person, session)
					}
				}
			})
		}
	}
}
