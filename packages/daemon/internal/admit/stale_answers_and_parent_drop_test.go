package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red tests of INFRA-4730 at 18e43fc9, on the fixes of ruling
// dispatch://INFRA-4730/comment/e5082925-c761-4013-a0ac-391d17ef3727, items 1 to 3, through the
// owner tree (seedOwnerTree): LEGION-1 with LEGION-2 (over LEGION-3) and LEGION-4 (over LEGION-5).
// The invariant each case checks is item 1 of ruling
// dispatch://INFRA-4730/comment/6ec85067-a4c2-4dbb-9f33-abfa048cce93: no pass reads a child in work
// under a root that is out of work, and no pass starts or marks anything there. The outbox's
// answers (intake.StatusRefused, intake.MovedSettled) are applied as its executors build them.

// ansRow is one queued status row of an issue with its id and its decoded payload, fence kept.
type ansRow struct {
	id    int64
	write record.StatusWrite
}

// ansStatusRows is every status row the outbox holds for key, oldest first.
func ansStatusRows(t *testing.T, rig *ownerRig, key string) []ansRow {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `select id, kind, issue, payload, returns from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindDispatchStatus), key)
	if err != nil {
		t.Fatalf("read the status rows of %s: %v", key, err)
	}
	defer rows.Close()
	var out []ansRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.Returns); err != nil {
			t.Fatalf("scan a status row of %s: %v", key, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode status row %d of %s: %v", row.ID, key, err)
		}
		out = append(out, ansRow{id: row.ID, write: payload.(record.StatusWrite)})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the status rows of %s: %v", key, err)
	}
	return out
}

// ansOneRow is key's one queued status row, failing the test where it holds none or more.
func ansOneRow(t *testing.T, rig *ownerRig, key string) ansRow {
	t.Helper()
	rows := ansStatusRows(t, rig, key)
	if len(rows) != 1 {
		t.Fatalf("premise: the status rows of %s = %+v, want one", key, rows)
	}
	return rows[0]
}

// ansCall applies the controller's set_status of call as its route does and answers the refusal,
// nil where the call was taken.
func ansCall(t *testing.T, rig *ownerRig, eventID string, call intake.StatusCallIssue) *intake.Refusal {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), rig.pool, "api", eventID,
		intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{call}},
		blockers.NewMirror(record.NewStore(), testProject), rig.engine, rig.admission)
	if err != nil {
		t.Fatalf("the controller's set_status %s on %s: %v", call.Status, call.Key, err)
	}
	if result.Refusal != nil {
		t.Logf("the controller's set_status %s (children %q, parent %q) on %s was refused %s: %s", call.Status, call.Children, call.Parent, call.Key,
			result.Refusal.Code, result.Refusal.Message)
	}
	return result.Refusal
}

// ansFact applies fact as the outbox applies the end of a status row, under id, through the
// tree's engine and admission.
func ansFact(t *testing.T, rig *ownerRig, id string, fact intake.Fact) {
	t.Helper()
	if result, err := intake.ApplyFact(context.Background(), rig.pool, "outbox", id, fact, rig.engine, rig.admission); err != nil || result.Refusal != nil {
		t.Fatalf("apply %T %s: %+v, %v", fact, id, result.Refusal, err)
	}
}

// ansLog logs every issue of the tree with its fence and its status rows.
func ansLog(t *testing.T, rig *ownerRig, when string) {
	t.Helper()
	for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
		got := issue(t, rig.pool, key)
		var rows []string
		for _, row := range ansStatusRows(t, rig, key) {
			moved := 0
			if row.write.Moved != nil {
				moved = len(*row.write.Moved)
			}
			rows = append(rows, fmt.Sprintf("#%d %s inc=%t unl=%t par=%t gen=%d entry=%d returns=%d moved=%d", row.id, row.write.Status,
				row.write.IncludeChildren, row.write.UnlinkChildren, row.write.IncludeParent, row.write.Generation, row.write.Entry, row.write.Returns, moved))
		}
		t.Logf("%s: %s phase=%s status=%s dispatch=%s returns=%d holds_gate=%t in_work=%t rows=%v", when, key, got.Phase, got.Status,
			got.DispatchStatus, got.Returns, got.HoldsGate, record.InLegionsWork(got), rows)
	}
}

// ansParents is the parent of each member in the owner tree.
var ansParents = map[string]string{ownerChild: ownerRoot, ownerGrandchild: ownerChild, ownerSibling: ownerRoot, ownerNephew: ownerSibling}

// ansAssertNoChildInWorkUnderOneOut holds the invariant on the record as it stands: no member in
// Legion's work under an ancestor that the record counts out of work.
func ansAssertNoChildInWorkUnderOneOut(t *testing.T, rig *ownerRig, when string) {
	t.Helper()
	for _, key := range gateMarkMembers {
		got := issue(t, rig.pool, key)
		if !record.InLegionsWork(got) {
			continue
		}
		for above := ansParents[key]; above != ""; above = ansParents[above] {
			if parent := issue(t, rig.pool, above); !record.InLegionsWork(parent) {
				t.Errorf("%s: %s stands in Legion's work (%s %s, Dispatch %s) under %s, which the record counts out of work (%s %s, Dispatch %s)",
					when, key, got.Phase, got.Status, got.DispatchStatus, above, parent.Phase, parent.Status, parent.DispatchStatus)
			}
		}
	}
}

// ansAssertPassStartsNothingUnderOneOut runs an admission pass and holds that it queues no start of
// a member under an ancestor out of work and marks no member as holding its own gate.
func ansAssertPassStartsNothingUnderOneOut(t *testing.T, rig *ownerRig, eventID string) {
	t.Helper()
	mark := irrLastID(t, rig)
	tick(t, rig.pool, rig.admission, eventID)
	ansLog(t, rig, "after the pass "+eventID)
	ansAssertNoChildInWorkUnderOneOut(t, rig, "after the pass "+eventID)
	for _, row := range irrRowsAfter(t, rig, mark) {
		start, ok := row.payload.(record.SuperviseRequest)
		if !ok || start.Op != "start" {
			continue
		}
		for above := ansParents[row.issue]; above != ""; above = ansParents[above] {
			if parent := issue(t, rig.pool, above); !record.InLegionsWork(parent) {
				t.Errorf("the pass %s queued a start of %s's %s while %s stands out of work (%s %s): %s", eventID, row.issue, start.Role, above,
					parent.Phase, parent.Status, irrDescribe(row))
			}
		}
	}
	for _, key := range gateMarkMembers {
		if got := issue(t, rig.pool, key); got.HoldsGate {
			t.Errorf("after the pass %s, %s holds its own gate (issues.holds_gate), want no mark: it never ran as a root in Dispatch", eventID, key)
		}
	}
}

// Item 1 of ruling e5082925: "Check every fact that an outbox row's answer makes for the same gap,
// not only CloseRefused." Item 3: "A row refused for good undoes every count it made." The
// controller's backlog with children include on LEGION-1 (row 1) counts backlog on LEGION-1 and its
// four members, and is sent. While Dispatch decides it, the controller sends the same call again
// (row 2): the call drops row 1 (a row the runner has leased included) and carries the four counts
// as its own (carriedMoved, undoDropped's kept). Then row 1's answer applies, as the outbox applies
// it after its reads of the moved issues, which Dispatch still shows in_progress since neither row
// landed: a refusal under Dispatch's parent rule (intake.StatusRefused, statusRefused), or a
// refusal for good (intake.MovedSettled with Kept false, movedSettled). Row 2 is still queued and
// counted, so the record must still hold LEGION-1 and every member out of work: no answer of a
// dropped row takes back a count that a later row made.
// The control (include icebox as row 2) counts the members at icebox, which row 1's undo of a
// backlog count leaves alone.
func TestAStaleAnswerOfASupersededIncludeRowTakesBackNoCountOfTheLaterRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second string
		answer string
	}{
		{"parent_rule_refusal_after_same_include_backlog", "backlog", "parent_rule"},
		{"refused_for_good_after_same_include_backlog", "backlog", "for_good"},
		{"control_refused_for_good_after_include_icebox", "icebox", "for_good"},
		{"control_parent_rule_refusal_after_include_icebox", "icebox", "parent_rule"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedOwnerTree(t, nil)
			seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
			if refusal := ansCall(t, rig, "b9a-first", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}); refusal != nil {
				t.Fatalf("premise: the first include backlog was refused")
			}
			first := ansOneRow(t, rig, ownerRoot)
			if first.write.Moved == nil || len(*first.write.Moved) != 4 {
				t.Fatalf("premise: row 1 moves %+v, want the four members", first.write.Moved)
			}
			if refusal := ansCall(t, rig, "b9a-second", intake.StatusCallIssue{Key: ownerRoot, Status: tc.second, Children: intake.IncludeArgument}); refusal != nil {
				t.Fatalf("premise: the second include %s was refused", tc.second)
			}
			ansLog(t, rig, "after the second call")
			for _, row := range ansStatusRows(t, rig, ownerRoot) {
				if row.id == first.id {
					t.Fatalf("premise: the second call left row 1 queued")
				}
			}
			for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
				if got := issue(t, rig.pool, key); record.InLegionsWork(got) || got.Status != tc.second {
					t.Fatalf("premise: %s after the second call = %s %s, want counted %s out of work", key, got.Phase, got.Status, tc.second)
				}
			}
			switch tc.answer {
			case "parent_rule":
				ansFact(t, rig, fmt.Sprintf("status-refused:%s:%d", ownerRoot, first.id), intake.StatusRefused{Issue: ownerRoot, Code: "PARENT_STATUS_CONFLICT",
					Generation: first.write.Generation, Entry: first.write.Entry, Returns: first.write.Returns, Status: first.write.Status,
					Issues: []string{"LEGION-6 (in_progress)"}, Controller: first.write.Controller, Undo: *first.write.Moved})
			case "for_good":
				ansFact(t, rig, fmt.Sprintf("status-moved:%s:%d", ownerRoot, first.id), intake.MovedSettled{Issue: ownerRoot, Row: first.id,
					Undo: *first.write.Moved, Kept: false})
			}
			ansLog(t, rig, "after row 1's answer")
			for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
				if got := issue(t, rig.pool, key); record.InLegionsWork(got) || got.Status != tc.second {
					t.Errorf("%s after the answer of dropped row 1 = %s %s (Dispatch %s): want the %s row 2 counted, out of work, since row 2 is still queued",
						key, got.Phase, got.Status, got.DispatchStatus, tc.second)
				}
			}
			ansAssertNoChildInWorkUnderOneOut(t, rig, "after row 1's answer")
			ansAssertPassStartsNothingUnderOneOut(t, rig, "b9a-pass")
		})
	}
}

// Item 1 of ruling e5082925, for the issues an include row moves: "an answer from before a stop
// and return" acts on nothing after the return. Row 1, the controller's backlog with children
// include on LEGION-1, is in flight. A person stops LEGION-1 with its tree (Dispatch's events,
// deepest first) and brings it back (LEGION-1, then each member, todo), and the controller then
// stops it again with children include (row 2), which counts each member at backlog again. Row 1's
// answer then applies: a refusal under the parent rule, or for good. Row 1 is of the entry before
// the return; the members' backlog counts are row 2's, still queued.
func TestAStaleIncludeAnswerFromBeforeAStopAndReturnTakesBackNoCountOfTheNextStop(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"parent_rule", "for_good"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			rig := seedOwnerTree(t, nil)
			seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
			if refusal := ansCall(t, rig, "b9a2-first", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}); refusal != nil {
				t.Fatalf("premise: the first include backlog was refused")
			}
			first := ansOneRow(t, rig, ownerRoot)
			for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
				rig.write(key, "backlog", "")
			}
			ansLog(t, rig, "after the person's stop")
			for _, key := range []string{ownerRoot, ownerChild, ownerSibling, ownerGrandchild, ownerNephew} {
				rig.write(key, "todo", "")
			}
			ansLog(t, rig, "after the person's return")
			if got := issue(t, rig.pool, ownerRoot); !record.InLegionsWork(got) {
				t.Fatalf("premise: %s after the person's return = %s %s, want it back in work", ownerRoot, got.Phase, got.Status)
			}
			if refusal := ansCall(t, rig, "b9a2-second", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument}); refusal != nil {
				t.Fatalf("premise: the second include backlog was refused")
			}
			ansLog(t, rig, "after the second call")
			for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
				if got := issue(t, rig.pool, key); record.InLegionsWork(got) {
					t.Fatalf("premise: %s after the second call = %s %s, want counted out of work", key, got.Phase, got.Status)
				}
			}
			undo := *first.write.Moved
			switch answer {
			case "parent_rule":
				ansFact(t, rig, fmt.Sprintf("status-refused:%s:%d", ownerRoot, first.id), intake.StatusRefused{Issue: ownerRoot, Code: "PARENT_STATUS_CONFLICT",
					Generation: first.write.Generation, Entry: first.write.Entry, Returns: first.write.Returns, Status: first.write.Status,
					Issues: []string{"LEGION-6 (in_progress)"}, Controller: first.write.Controller, Undo: undo})
			case "for_good":
				ansFact(t, rig, fmt.Sprintf("status-moved:%s:%d", ownerRoot, first.id), intake.MovedSettled{Issue: ownerRoot, Row: first.id, Undo: undo, Kept: false})
			}
			ansLog(t, rig, "after row 1's answer")
			for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
				if got := issue(t, rig.pool, key); record.InLegionsWork(got) {
					t.Errorf("%s after the answer of row 1, from before the stop and return = %s %s (Dispatch %s): want row 2's backlog counted, out of work",
						key, got.Phase, got.Status, got.DispatchStatus)
				}
			}
			ansAssertNoChildInWorkUnderOneOut(t, rig, "after row 1's answer")
			ansAssertPassStartsNothingUnderOneOut(t, rig, "b9a2-pass")
		})
	}
}

// Item 2 of ruling e5082925, for a dropped row that moved a parent: does the call's judgement use
// the parent's restored status? The whole tree is stopped by persons. The controller's todo with
// parent include on LEGION-2 counts in_progress on LEGION-1 (row 1). The controller's plain todo on
// LEGION-4 is then judged on LEGION-1 counted in work, so it needs no parent include, and counts
// LEGION-4 back in work. Then the controller's plain backlog on LEGION-2 drops row 1, which takes
// LEGION-1 back to the backlog Dispatch shows (undoDropped): LEGION-4 would stand in work under
// LEGION-1 out of work. The call is to be judged on the record after its drop: refused, or taken
// with nothing in work under LEGION-1 out of work, and no pass starts LEGION-4 under it.
func TestAPlainBacklogDroppingARowThatMovedTheParentLeavesNoSiblingInWorkUnderIt(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
		rig.write(key, "backlog", "")
	}
	tick(t, rig.pool, rig.admission, "b9b4-stopped")
	if refusal := ansCall(t, rig, "b9b4-include-todo", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument}); refusal != nil {
		t.Fatalf("premise: the todo with parent include on %s was refused", ownerChild)
	}
	if refusal := ansCall(t, rig, "b9b4-sibling-todo", intake.StatusCallIssue{Key: ownerSibling, Status: "todo"}); refusal != nil {
		t.Fatalf("premise: the plain todo on %s, under %s counted in work, was refused %s", ownerSibling, ownerRoot, refusal.Code)
	}
	ansLog(t, rig, "after the sibling's todo")
	if got := issue(t, rig.pool, ownerSibling); !record.InLegionsWork(got) {
		t.Fatalf("premise: %s after its todo = %s %s, want it counted back in work", ownerSibling, got.Phase, got.Status)
	}
	refusal := ansCall(t, rig, "b9b4-plain-backlog", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
	ansLog(t, rig, "after the plain backlog")
	if refusal == nil {
		t.Logf("the plain backlog on %s was taken", ownerChild)
	}
	ansAssertNoChildInWorkUnderOneOut(t, rig, "after the plain backlog")
	ansAssertPassStartsNothingUnderOneOut(t, rig, "b9b4-pass")
}
