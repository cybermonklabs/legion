package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRuleHoldsOnlyInTheProjectsItLists(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, writer := range ruleStatusWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			listedParent := rig.fileIn(t, ruleProject, writer.name+": a listed project's parent", "in_progress", "")
			listedChild := rig.fileIn(t, ruleProject, writer.name+": its open child", "todo", listedParent)
			closing := writer.write(listedParent, "done")
			requireRefusedByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, listedParent, "in_progress", "")
			rig.requireIssue(t, listedChild, "todo", listedParent)

			unlistedParent := rig.fileIn(t, ruleUnlistedProject, writer.name+": an unlisted project's parent", "in_progress", "")
			unlistedChild := rig.fileIn(t, ruleUnlistedProject, writer.name+": its open child", "todo", unlistedParent)
			closing = writer.write(unlistedParent, "done")
			requireTakenByTheRule(t, closing, rig.send(t, closing))
			rig.requireIssue(t, unlistedParent, "done", "")
			rig.requireIssue(t, unlistedChild, "todo", unlistedParent)
		})
	}
}

func TestAListedParentCannotCloseOverAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Listed parent over an unlisted open child", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Unlisted open child", "todo", parent)
	closing := patchOf(parent, map[string]any{"status": "done"})
	requireRefusedByTheRule(t, closing, rig.send(t, closing))
	rig.requireIssue(t, parent, "in_progress", "")
	rig.requireIssue(t, child, "todo", parent)
}

func TestAnUnlistedChildsReopenMovesItsClosedListedParent(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted child", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	reopen := patchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.send(t, reopen))
	rig.requireIssue(t, child, "todo", parent)
	rig.requireIssue(t, parent, "in_progress", "")
	for key, status := range map[string]string{child: "todo", parent: "in_progress"} {
		var count int
		err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
			where engine_issue_key=$1 and type='issue.status_changed'
			and engine_payload->'payload'->>'old_status'='done'
			and engine_payload->'payload'->>'new_status'=$2`, key, status).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("%s: %d reopen facts (want one), error %v", key, count, err)
		}
	}
}

func TestCrossProjectReopenWaitsForTheLowerProjectBeforeTakingTheHigher(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed parent in the lower project", "in_progress", "")
	child := rig.fileIn(t, ruleUnlistedProject, "Closed child in the higher project", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	ctx := t.Context()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var cursor int64
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project=$1 for update`, ruleProject).Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	reopen := patchOf(child, map[string]any{"status": "todo"})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.send(t, reopen) }()
	joined := false
	defer func() {
		_ = holder.Rollback(ctx)
		if !joined {
			testwait.Receive(t, "reopen finishes after release of its project counter", done)
		}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	if err := holder.QueryRow(ctx, `select last from project_event_seq where project=$1 for update nowait`, ruleUnlistedProject).Scan(&cursor); err != nil {
		t.Fatalf("the reopen took %s before it could take %s: %v", ruleUnlistedProject, ruleProject, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "reopen after both counters are free", done)
	joined = true
	requireTakenByTheRule(t, reopen, response)
	rig.requireIssue(t, parent, "in_progress", "")
}

func TestACreateUnderAClosedListedParentRefusesAnUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent of no new child", "done", "")
	write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleUnlistedProject, "title": "Unlisted child filed under it", "parent": parent, "force": true}}
	requireRefusedByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedListedParentRefusesAnOpenUnlistedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleProject, "Closed listed parent of no moved child", "done", "")
	moved := rig.fileIn(t, ruleUnlistedProject, "Unlisted open issue kept off it", "todo", "")
	write := patchOf(moved, map[string]any{"parent": parent})
	requireRefusedByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, moved, "todo", "")
	rig.requireIssue(t, parent, "done", "")
}

func TestAnUnlistedParentCanCloseOverAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Unlisted parent over a listed open child", "in_progress", "")
	child := rig.fileIn(t, ruleProject, "Listed open child", "todo", parent)
	closing := patchOf(parent, map[string]any{"status": "done"})
	requireTakenByTheRule(t, closing, rig.send(t, closing))
	rig.requireIssue(t, parent, "done", "")
	rig.requireIssue(t, child, "todo", parent)
}

func TestAListedChildsReopenLeavesItsUnlistedParentClosed(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent", "in_progress", "")
	child := rig.fileIn(t, ruleProject, "Closed listed child", "done", parent)
	setIssueStatus(t, rig.handler, parent, "done")
	reopen := patchOf(child, map[string]any{"status": "todo"})
	requireTakenByTheRule(t, reopen, rig.send(t, reopen))
	rig.requireIssue(t, child, "todo", parent)
	rig.requireIssue(t, parent, "done", "")
}

func TestACreateUnderAClosedUnlistedParentTakesAListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent of a new child", "done", "")
	write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": ruleProject, "title": "Listed child filed under it", "parent": parent, "force": true}}
	requireTakenByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, parent, "done", "")
}

func TestAMoveUnderAClosedUnlistedParentTakesAnOpenListedChild(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	parent := rig.fileIn(t, ruleUnlistedProject, "Closed unlisted parent of a moved child", "done", "")
	moved := rig.fileIn(t, ruleProject, "Listed open issue moved under it", "todo", "")
	write := patchOf(moved, map[string]any{"parent": parent})
	requireTakenByTheRule(t, write, rig.send(t, write))
	rig.requireIssue(t, moved, "todo", parent)
	rig.requireIssue(t, parent, "done", "")
}

func TestACreateOrMoveUnderAClosedParentIsRefusedWhileAListedClosedIssueAboveWouldGainAnOpenOne(t *testing.T) {
	t.Parallel()
	rig := newListedRuleRig(t)
	for _, row := range []struct {
		name, project string
		move          bool
	}{
		{"create listed child", ruleProject, false},
		{"create unlisted child", ruleUnlistedProject, false},
		{"move listed child", ruleProject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grandparent := rig.fileIn(t, ruleProject, row.name+": listed grandparent", "in_progress", "")
			parent := rig.fileIn(t, ruleUnlistedProject, row.name+": closed unlisted parent", "done", grandparent)
			setIssueStatus(t, rig.handler, grandparent, "done")
			if row.move {
				moved := rig.fileIn(t, row.project, "Listed open issue kept off the closed parent", "todo", "")
				write := patchOf(moved, map[string]any{"parent": parent})
				requireRefusedByTheRule(t, write, rig.send(t, write))
				rig.requireIssue(t, moved, "todo", "")
			} else {
				write := ruleWrite{http.MethodPost, "/api/v1/issues", map[string]any{"project": row.project, "title": row.name, "parent": parent, "force": true}}
				requireRefusedByTheRule(t, write, rig.send(t, write))
			}
			rig.requireIssue(t, grandparent, "done", "")
			rig.requireIssue(t, parent, "done", grandparent)
			var children int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1`, parent).Scan(&children); err != nil || children != 0 {
				t.Errorf("the refused write left %d issues under %s (%v), want none", children, parent, err)
			}
		})
	}
}

func TestAStatusChangeThatReopensNamesTheClosedIssuesItMoves(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	top := rig.file(t, "Closed top", "in_progress", "")
	upper := rig.file(t, "Closed upper issue", "in_progress", top)
	leaf := rig.file(t, "Closed leaf", "done", upper)
	setIssueStatus(t, rig.handler, upper, "done")
	setIssueStatus(t, rig.handler, top, "done")
	want := []string{leaf + " todo", upper + " in_progress", top + " in_progress"}
	changed := func(t *testing.T, label string, response *httptest.ResponseRecorder) []string {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%.400s, want 200", label, response.Code, response.Body.String())
		}
		var answer struct {
			Changed []struct{ Key, Status string } `json:"changed"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: decode %s: %v", label, response.Body.String(), err)
		}
		got := make([]string, 0, len(answer.Changed))
		for _, entry := range answer.Changed {
			got = append(got, entry.Key+" "+entry.Status)
		}
		return got
	}
	path := "/api/v1/issues/" + leaf + "/status-change"
	if got := changed(t, "the dry run", dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo", "dry_run": true}, "alice")); !slices.Equal(got, want) {
		t.Errorf("the dry run lists %q, want %q", got, want)
	}
	rig.requireIssue(t, top, "done", "")
	const key = "reopen-under-closed-issues"
	first := changed(t, "the call", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key))
	if !slices.Equal(first, want) {
		t.Errorf("the call's answer lists %q, want %q", first, want)
	}
	rig.requireIssue(t, upper, "in_progress", top)
	rig.requireIssue(t, top, "in_progress", "")
	if again := changed(t, "the repeat", keyedRequest(t, rig.handler, http.MethodPost, path, map[string]any{"status": "todo"}, "alice", key)); !slices.Equal(again, first) {
		t.Errorf("the repeat under the same key lists %q, want the first answer's %q", again, first)
	}
}
