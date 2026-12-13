package api

import (
	"net/http"
	"slices"
	"testing"
)

// TestABlockerChangeThroughTheBarIsUndoneToTheEarlierList: a plan that files an issue, makes an
// existing issue wait on it ("$0") and on another, and drops one of the issue's blockers, approved
// through the bar, changes only the links each change names: the add sends its keys as needs_add
// and the remove as needs_remove (goingTranslateBlockers), so the link neither names stays. Undo
// walks the run newest first and writes back the whole blocked-by list each change found, which
// it reads off the issue route's answer (goingBlockersChanged), so the issue is blocked by
// exactly the issues it was blocked by before the run, and the issue the run filed is closed.
func TestABlockerChangeThroughTheBarIsUndoneToTheEarlierList(t *testing.T) {
	t.Parallel()
	rig := newGoingPlanRig(t)
	issue := rig.issue(t, "Waits on others")
	kept, dropped, added := rig.issue(t, "Blocker that stays"), rig.issue(t, "Blocker that goes"), rig.issue(t, "Blocker that comes")
	rig.fixture(t, "alice", http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"blocked_by": []string{kept, dropped}})
	before := rig.blockersOf(t, issue)

	run := rig.ran(t, "file New blocker, make Waits on others wait on it and on Blocker that comes, and drop Blocker that goes",
		goingChange("dispatch_issue", map[string]any{"project": "DEMO", "title": "New blocker", "force": true,
			"spec": "The work Waits on others waits on.\n"}),
		goingChange("dispatch_issue_blocker_add", map[string]any{"issue": issue, "blocked_by": []any{"$0", added}}, 0),
		goingChange("dispatch_issue_blocker_remove", map[string]any{"issue": issue, "blocked_by": []any{dropped}}),
	)
	after := rig.blockersOf(t, issue)
	filed := slices.DeleteFunc(slices.Clone(after), func(key string) bool { return key == kept || key == added })
	if len(filed) != 1 || len(after) != 3 || !slices.Contains(after, kept) || !slices.Contains(after, added) {
		t.Fatalf("after the run %s is blocked by %v, want %s, %s and the issue the run filed", issue, after, kept, added)
	}
	if title := rig.title(t, filed[0]); title != "New blocker" {
		t.Fatalf("%s blocks %s and is titled %q, want the issue the run filed, New blocker", filed[0], issue, title)
	}

	for _, line := range rig.undone(t, run, "dispatch_issue_blocker_remove", "dispatch_issue_blocker_add", "dispatch_issue") {
		if !line.Outcome.OK {
			t.Fatalf("Undo of %s answered %+v, want it undone", line.Tool, line)
		}
	}
	if got := rig.blockersOf(t, issue); !slices.Equal(got, before) {
		t.Fatalf("after Undo %s is blocked by %v, want %v, the list it held before the run", issue, got, before)
	}
	if status := rig.issueRead(t, filed[0]).Status; status != "done" {
		t.Fatalf("the issue the run filed is %s after Undo, want it closed", status)
	}
}

// blockersOf is the keys issue is blocked by now, sorted.
func (rig goingPlanRig) blockersOf(t *testing.T, issue string) []string {
	t.Helper()
	keys := slices.Clone(rig.issueRead(t, issue).BlockedBy)
	slices.Sort(keys)
	return keys
}

// sortedKeys is keys, sorted.
func sortedKeys(keys ...string) []string {
	slices.Sort(keys)
	return keys
}
