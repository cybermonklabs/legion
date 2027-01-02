package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func joinedAfterBoard() (*gcBoard, int64) {
	board := &gcBoard{issues: map[string]*gcBoardIssue{}, events: map[gcEventKey]json.RawMessage{}, nextID: 7000}
	board.put(gcParent, "in_progress", "", true)
	board.put(gcStopped, "in_progress", gcParent, false)
	board.put(gcMiddle, record.DoneStatus, gcStopped, false)
	board.put(gcGrandchild, "in_progress", gcMiddle, true)
	board.put(sjaEarly, "in_progress", gcStopped, true)
	board.put(sjaBefore, "in_progress", "", true)
	board.put(sjaLate, "in_progress", "", true)
	board.put(sjaLateBelow, "in_progress", "", true)
	board.put(sjaLateChild, "in_progress", sjaLate, true)
	board.reparent(sjaBefore, gcStopped)
	board.storeStatus(gcMiddle, gcStopped, record.DoneStatus, "status", "closed_at")
	board.setStatus(gcStopped, "backlog")
	move := board.store(gcStopped, "issue.updated", gcPerson, map[string]any{"key": gcStopped, "title": gcStopped,
		"status": "backlog", "rank": "V", "labels": []string{}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcParent})
	board.setStatus(sjaEarly, "in_review")
	board.store(sjaEarly, "issue.updated", gcPerson, map[string]any{"key": sjaEarly, "title": sjaEarly, "status": "in_review",
		"rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": gcStopped})
	board.store(sjaEarly, "issue.stopped", gcPerson, map[string]any{"by": gcStopped, "by_seq": move.Revision, "cause": "backlog"})
	board.storeStatus(gcMiddle, gcStopped, record.DoneStatus, "title")
	board.reparent(sjaLate, gcStopped)
	board.reparent(sjaLateBelow, gcMiddle)
	return board, move.Event
}

func (b *gcBoard) storeStatus(key, parent, status string, changed ...string) {
	b.storeStatusBy(gcPerson, key, parent, status, changed...)
}

func (b *gcBoard) storeStatusBy(actor dispatch.Actor, key, parent, status string, changed ...string) {
	b.setStatus(key, status)
	b.store(key, "issue.updated", actor, map[string]any{"key": key, "title": key, "status": status, "rank": "Y", "labels": []string{},
		"resolved_repo": gcRepo, "changed": changed, "parent": parent})
}

// TestTheStopWalkLeavesOutWhatJoinedBeneathTheStoppedIssueAfterTheStop reads the walk the custody
// write and the workflow's stop both take from Dispatch's children (lifecycleIssues). What the tree
// held at the move is marked or walked: sjaEarly, sjaBefore and the grandchild beneath the closed
// intermediate, which the walk passes through. sjaEarly's own status move and its notice after the
// stop do not change its place. What joined after the move is neither marked nor walked: sjaLate,
// sjaLateBelow and sjaLateChild.
func TestTheStopWalkLeavesOutWhatJoinedBeneathTheStoppedIssueAfterTheStop(t *testing.T) {
	t.Parallel()
	board, move := joinedAfterBoard()
	targets, walked, joined, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, true, move)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(targets)
	slices.Sort(walked)
	slices.Sort(joined)
	if want := []string{sjaEarly, sjaBefore, gcStopped, gcGrandchild}; !slices.Equal(targets, sortedKeys(want)) {
		t.Errorf("the stop of %s at event %d marks %v, want %v: work that joined the tree after the stop is no recipient of it",
			gcStopped, move, targets, sortedKeys(want))
	}
	if want := []string{sjaEarly, sjaBefore, gcMiddle, gcGrandchild}; !slices.Equal(walked, sortedKeys(want)) {
		t.Errorf("the stop of %s at event %d walks %v, want %v: the workflow's stop reaches the trees beneath what it walks",
			gcStopped, move, walked, sortedKeys(want))
	}
	if want := []string{sjaLate, sjaLateBelow, sjaLateChild}; !slices.Equal(joined, sortedKeys(want)) {
		t.Errorf("the stop of %s at event %d answers %v as joined after it, want %v", gcStopped, move, joined, sortedKeys(want))
	}
}

// TestTheStopWalkLeavesAloneAChildThatWasClosedAtTheStop reopens two children after the stop: the
// intermediate that was closed when the stop was made, and sjaBefore, which was open then and closed
// later. The stop reached only the second, and the grandchild beneath the first.
func TestTheStopWalkLeavesAloneAChildThatWasClosedAtTheStop(t *testing.T) {
	t.Parallel()
	board, move := joinedAfterBoard()
	board.storeStatus(gcMiddle, gcStopped, "todo", "status", "closed_at")
	board.storeStatus(sjaBefore, gcStopped, record.DoneStatus, "status", "closed_at")
	board.storeStatus(sjaBefore, gcStopped, "todo", "status", "closed_at")
	targets, walked, joined, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, true, move)
	if err != nil {
		t.Fatal(err)
	}
	if want := sortedKeys([]string{sjaEarly, sjaBefore, gcStopped, gcGrandchild}); !slices.Equal(sortedKeys(targets), want) {
		t.Errorf("the stop of %s at event %d marks %v, want %v: it reached no child that was closed then", gcStopped, move, sortedKeys(targets), want)
	}
	if want := sortedKeys([]string{sjaEarly, sjaBefore, gcMiddle, gcGrandchild}); !slices.Equal(sortedKeys(walked), want) {
		t.Errorf("the stop of %s at event %d walks %v, want %v: the trees beneath a child it leaves alone are its to reach", gcStopped, move, sortedKeys(walked), want)
	}
	if want := sortedKeys([]string{gcMiddle, sjaLate, sjaLateBelow, sjaLateChild}); !slices.Equal(sortedKeys(joined), want) {
		t.Errorf("the stop of %s at event %d leaves %v as they stand, want %v", gcStopped, move, sortedKeys(joined), want)
	}
}

// TestTheStopHoldsAChildThatOnlyAnAgentReopened reads who reopened the intermediate that was closed
// when the stop was made. An edit carries the status that stands, so a person's edit after an agent's
// todo is no todo of theirs.
func TestTheStopHoldsAChildThatOnlyAnAgentReopened(t *testing.T) {
	t.Parallel()
	moves := func(actor dispatch.Actor, status, role string) func(*gcBoard) {
		return func(board *gcBoard) {
			payload := map[string]any{"key": gcMiddle, "title": gcMiddle, "status": status, "rank": "Y", "labels": []string{},
				"resolved_repo": gcRepo, "changed": []string{"status", "closed_at"}, "parent": gcStopped}
			if role != "" {
				payload["status_role"] = role
			}
			board.setStatus(gcMiddle, status)
			board.store(gcMiddle, "issue.updated", actor, payload)
		}
	}
	session := moves(gcManager, "todo", "")
	for name, row := range map[string]struct {
		reopens []func(*gcBoard)
		held    bool
	}{
		"the controller": {reopens: []func(*gcBoard){moves(gcManager, "todo", "controller")}},
		"the daemon":     {reopens: []func(*gcBoard){moves(dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(gcMiddle)}, "todo", "")}},
		"a session, then a person's edit": {held: true, reopens: []func(*gcBoard){session, func(board *gcBoard) {
			board.storeStatus(gcMiddle, gcStopped, "todo", "title")
		}}},
		"a person, who did not set it to todo": {held: true, reopens: []func(*gcBoard){moves(gcPerson, "in_progress", "")}},
		"a person, then a session after another close": {held: true, reopens: []func(*gcBoard){
			moves(gcPerson, "todo", ""), moves(gcPerson, record.DoneStatus, ""), session}},
		"a todo that cannot be read": {held: true, reopens: []func(*gcBoard){func(board *gcBoard) {
			board.setStatus(gcMiddle, "todo")
			board.store(gcMiddle, "issue.updated", gcPerson, map[string]any{"key": gcMiddle, "status": "todo", "labels": "legion", "changed": []string{"status"}, "parent": gcStopped})
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board, move := joinedAfterBoard()
			for _, reopen := range row.reopens {
				reopen(board)
			}
			targets, _, joined, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, true, move)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(targets, gcMiddle) != row.held || slices.Contains(joined, gcMiddle) == row.held || !slices.Contains(targets, sjaEarly) {
				t.Errorf("the stop of %s at event %d marks %v and leaves %v as they stand; want %s held: %t, and %s marked",
					gcStopped, move, sortedKeys(targets), sortedKeys(joined), gcMiddle, row.held, sjaEarly)
			}
		})
	}
}

// TestTheStopWalkWithNoMoveEventMarksWhatDispatchShows is the control for an unknown cut: with no
// event of the move to order by, the walk has nothing to tell a late arrival by and keeps every
// descendant Dispatch shows, as before.
func TestTheStopWalkWithNoMoveEventMarksWhatDispatchShows(t *testing.T) {
	t.Parallel()
	board, _ := joinedAfterBoard()
	targets, _, joined, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(targets)
	if want := sortedKeys([]string{sjaEarly, sjaBefore, gcGrandchild, sjaLate, sjaLateBelow, sjaLateChild}); !slices.Equal(targets, want) {
		t.Errorf("the walk with no move event marks %v, want %v", targets, want)
	}
	if len(joined) != 0 {
		t.Errorf("the walk with no move event answers %v as joined after the stop, want none", joined)
	}
}

func sortedKeys(keys []string) []string {
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return sorted
}
