package daemon

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Before it takes a root's backlog, the daemon reads the root's events since its record for a verified
// close that the stop must not overtake (recoverVerifiedCloseBeforeTaskStop). A parent that the root
// gained and lost while its notifications were lost read as no history, so the workflow held the stop
// for history it could never get (TaskRootStatusWaitsForHistory): the stop marked the root and its child,
// and both stayed at work (R36, R53).

var backlogStopParentGapRoutes = []struct {
	name string
	take func(t *testing.T, rig *backlogStopRig, backlog intake.DispatchIssue)
}{
	{name: "the backlog delivered after the gap", take: func(t *testing.T, rig *backlogStopRig, backlog intake.DispatchIssue) {
		rig.receive(t, backlog)
	}},
	{name: "the give-up's read", take: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
		rig.giveUp(t, backlogStopRoot)
	}},
	{name: "the gap's roster read", take: func(t *testing.T, rig *backlogStopRig, _ intake.DispatchIssue) {
		rig.rosterRead(t)
	}},
}

// backlogStopRetitledAndBack changes the root's title and changes it back: two lost events that change
// no parent, the control for two that do.
func backlogStopRetitledAndBack(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Title = "Retitled" })
	rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Title = backlogStopRoot })
}

// backlogStopParentGainedAndLost files the root under the waiting root and takes it out again.
func backlogStopParentGainedAndLost(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	over := backlogStopWaiting
	rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Parent = &over })
	rig.client.move(t, backlogStopRoot, "parent", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Parent = nil })
}

func TestBacklogStopAPersonsBacklogOfARootWhoseParentChangedDuringLostNoticesEndsTheRootsAndTheChildsWork(t *testing.T) {
	t.Parallel()
	for _, route := range backlogStopParentGapRoutes {
		for _, key := range []string{backlogStopRoot, backlogStopChild} {
			t.Run(route.name+"/"+key, func(t *testing.T) {
				t.Parallel()
				afterTheGap := func(gap func(*testing.T, *backlogStopRig)) func(*testing.T, *backlogStopRig) {
					return func(t *testing.T, rig *backlogStopRig) {
						withBacklogStopChild(t, rig)
						gap(t, rig)
						route.take(t, rig, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
						rig.pass(t)
					}
				}
				want, wantActor := backlogStopPath(t, "the control, a title changed and changed back in the gap", key, true, afterTheGap(backlogStopRetitledAndBack))
				if want.StoppedBy != backlogStopRoot || want.Phase == phase.Implementing {
					t.Fatalf("after the control's backlog of %s, %s is at %+v, want it stopped by %s and out of the workflow: the control cannot fail",
						backlogStopRoot, key, want, backlogStopRoot)
				}
				got, actor := backlogStopPath(t, "a parent gained and lost in the gap", key, true, afterTheGap(backlogStopParentGainedAndLost))
				if got != want || actor != wantActor {
					t.Fatalf("after the backlog of %s whose parent changed in the gap, %s is at %+v stopped by the actor %q, want it as where no parent changed, %+v by %q",
						backlogStopRoot, key, got, actor, want, wantActor)
				}
			})
		}
	}
}

// The history read still takes a verified close that the gap holds before the stop, as where no parent
// changed, whether the parent changed before the close or after it (native_parked_close_cursor_test.go
// holds the same without a parent change). The root has no child: Dispatch refuses to close a parent over
// an open child (CLOSE_CHILD_OPEN).
func TestBacklogStopARootWhoseParentChangedDuringLostNoticesTakesTheVerifiedCloseTheGapHoldsBeforeItsStop(t *testing.T) {
	t.Parallel()
	for _, route := range backlogStopParentGapRoutes {
		for _, afterTheClose := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/the parent changed after the close %t", route.name, afterTheClose), func(t *testing.T) {
				t.Parallel()
				type end struct {
					view   backlogStopView
					actor  string
					closed bool
				}
				withTheGap := func(gap func(*testing.T, *backlogStopRig)) func(*testing.T, *backlogStopRig) {
					return func(t *testing.T, rig *backlogStopRig) {
						if !afterTheClose {
							gap(t, rig)
						}
						rig.client.move(t, backlogStopRoot, "status", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(backlogStopRoot)},
							backlogStopTo(record.DoneStatus))
						backlogStopRewriteNewest(t, rig, backlogStopRoot, map[string]any{
							"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}})
						if afterTheClose {
							gap(t, rig)
						}
						rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
						reopen := backlogStopRewriteNewest(t, rig, backlogStopRoot, map[string]any{"changed": []string{"status", "closed_at"}, "closed_at": nil})
						route.take(t, rig, reopen)
						rig.pass(t)
					}
				}
				run := func(name string, gap func(*testing.T, *backlogStopRig)) end {
					t.Helper()
					var closed bool
					view, actor := backlogStopPath(t, name, backlogStopRoot, true, func(t *testing.T, rig *backlogStopRig) {
						withTheGap(gap)(t, rig)
						closed = readIssue(t, rig.w.pool, backlogStopRoot).ClosedOnChecksAt != nil
					})
					return end{view: view, actor: actor, closed: closed}
				}
				want := run("the control, a title changed and changed back in the gap", backlogStopRetitledAndBack)
				if !want.closed || want.view.Phase == phase.Implementing {
					t.Fatalf("after the control's gap, %s is at %+v with its verified close taken %t, want the close taken and the root out of the workflow: the control cannot fail",
						backlogStopRoot, want.view, want.closed)
				}
				if got := run("a parent gained and lost in the gap", backlogStopParentGainedAndLost); got != want {
					t.Fatalf("after the gap in which %s's parent changed, it is at %+v, want it as where no parent changed, %+v", backlogStopRoot, got, want)
				}
			})
		}
	}
}

// backlogStopRewriteNewest sets fields in the payload of key's newest stored event, as Dispatch writes
// them for a move that the stand-in's move does not shape, and returns the event's fact.
func backlogStopRewriteNewest(t *testing.T, rig *backlogStopRig, key string, fields map[string]any) intake.DispatchIssue {
	t.Helper()
	rig.client.mu.Lock()
	defer rig.client.mu.Unlock()
	log := rig.client.logs[key]
	var event map[string]any
	if err := json.Unmarshal(log[len(log)-1], &event); err != nil {
		t.Fatal(err)
	}
	payload := event["payload"].(map[string]any)
	for name, value := range fields {
		payload[name] = value
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	log[len(log)-1] = raw
	fact, _, err := intake.DecodeDispatchEvent("CAPTURE", key, raw)
	if err != nil {
		t.Fatalf("decode the rewritten event of %s: %v", key, err)
	}
	return fact.(intake.DispatchIssue)
}
