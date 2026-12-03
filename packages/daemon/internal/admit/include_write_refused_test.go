package admit

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// includeRow is the status row with an option of Dispatch's status-change route that the outbox
// holds for key, decoded with the run, the phase entry and the count of returns it is fenced at,
// failing the test where it holds no such row or more than one.
func (r *ownerRig) includeRow(key string) record.StatusWrite {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select kind, issue, payload, returns from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindDispatchStatus), key)
	if err != nil {
		r.t.Fatalf("read the status rows of %s: %v", key, err)
	}
	defer rows.Close()
	var found []record.StatusWrite
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.Kind, &row.Issue, &row.Payload, &row.Returns); err != nil {
			r.t.Fatalf("scan a status row of %s: %v", key, err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode a status row of %s: %v", key, err)
		}
		if write := payload.(record.StatusWrite); write.HasOption() {
			found = append(found, write)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("iterate the status rows of %s: %v", key, err)
	}
	if len(found) != 1 {
		r.t.Fatalf("the status rows of %s with an option = %+v, want one", key, found)
	}
	return found[0]
}

// refuseIncludeRow applies Dispatch's PARENT_STATUS_CONFLICT on key's row with an option as the
// outbox applies it (the daemon's parentRuleRefused and statusRefusedFact): one fact with the
// row's run, phase entry, status and controller, named, the issue Dispatch's refusal names, and
// each issue the row says its option moves (record.StatusWrite.Moved), which the outbox reads
// first and finds unmoved in Dispatch, since Dispatch refused the whole write (movedToUndo).
func (r *ownerRig) refuseIncludeRow(key, named string) {
	r.t.Helper()
	write := r.includeRow(key)
	id := irrIncludeRowID(r.t, r, key)
	if write.Moved == nil {
		r.t.Fatalf("premise: the write of %s on %s names no issue its option moves", write.Status, key)
	}
	refused := intake.StatusRefused{Issue: key, Row: id, Generation: write.Generation, Entry: write.Entry, Returns: write.Returns, Status: write.Status,
		Issues: []string{named}, Controller: write.Controller, Undo: *write.Moved}
	if result, err := intake.ApplyFact(context.Background(), r.pool, "outbox", fmt.Sprintf("status-refused:%s:%d", key, id), refused,
		r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply Dispatch's refusal of the write of %s on %s: %+v, %v", write.Status, key, result.Refusal, err)
	}
}

// controllerCall applies the controller's set_status of call as its route does (api's
// issueStatus), failing the test where the call is refused.
func (r *ownerRig) controllerCall(eventID string, call intake.StatusCallIssue) {
	r.t.Helper()
	result, err := intake.ApplyFact(context.Background(), r.pool, "api", eventID,
		intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{call}},
		blockers.NewMirror(record.NewStore(), testProject), r.engine, r.admission)
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("premise: the controller's set_status %s on %s = %+v, %v, want it taken", call.Status, call.Key, result.Refusal, err)
	}
}

// assertRefusalTold holds that the controller is told the refusal of key's write once.
func (r *ownerRig) assertRefusalTold(key string) {
	r.t.Helper()
	var told []string
	for _, notice := range payloadsOf[record.ControllerNotice](rowsFor(r.sinceSettle(), key)) {
		if notice.Kind == "message-refused" {
			told = append(told, notice.Reason)
		}
	}
	if len(told) != 1 {
		r.t.Fatalf("the controller's message-refused notices of %s = %q, want one", key, told)
	}
}

// Ruling dispatch://INFRA-4730/comment/6ec85067-a4c2-4dbb-9f33-abfa048cce93, item 1: "A refusal
// undoes the status on all of them, as decision 12 does for the named issue." The controller's
// set_status with an include option counts the status it writes on every issue the option moves
// beside the named one (workflow's countCallWrite, record.StatusWrite.Moved), so Dispatch's
// PARENT_STATUS_CONFLICT on that write, which moves none of them, leaves each at the status
// Dispatch shows of it: the refusal's one fact takes back the named issue and every issue the
// write moved that the outbox read unmoved before it applied the refusal (the daemon's
// parentRuleRefused, workflow's statusRefused and undoMoved), each back where it stood before the
// call.
//
//   - children=include: the controller's backlog on LEGION-1 counts the backlog on each issue in
//     work under it, deepest first (LEGION-3 and LEGION-5, then LEGION-2 and LEGION-4). Refused,
//     the root and each of those four come back into work at the in_progress Dispatch shows, each
//     in the phase it stood in, and no admission pass after marks any of them as holding its own
//     gate (the tester's assertNoMemberGate).
//   - parent=include: with the whole tree stopped by persons, the controller's todo on LEGION-2
//     counts the in_progress include_parent writes on LEGION-1. Refused, LEGION-2 and LEGION-1 both
//     leave work again at the backlog Dispatch shows. LEGION-2 and every other member keep the
//     phase they were stopped in; LEGION-1 keeps awaiting_children, where the call's own pass put
//     it once LEGION-2 stood in work under it (R11 of dispatch://INFRA-3320): the undo takes back
//     the status and its counts, not a pass's later move (ruling 2 of the same comment).
//
// Negative control, run when this was written and then reverted: with the refusal undoing the
// named issue alone (statusRefused calling no undoMoved), each moved issue stayed at the status the
// write counted and both cases failed.
func TestARefusedIncludeWriteLeavesEveryIssueItMovedAtItsStatusInDispatch(t *testing.T) {
	t.Parallel()
	t.Run("children=include", func(t *testing.T) {
		t.Parallel()
		rig := seedOwnerTree(t, nil)
		seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
		stood := gateMarkPhases(t, rig)

		rig.controllerCall("refused-include-children-backlog",
			intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument})
		want := []record.MovedStatus{{Issue: ownerGrandchild, Status: "backlog"}, {Issue: ownerNephew, Status: "backlog"},
			{Issue: ownerChild, Status: "backlog"}, {Issue: ownerSibling, Status: "backlog"}}
		if write := rig.includeRow(ownerRoot); write.Moved == nil || !reflect.DeepEqual(*write.Moved, want) {
			t.Fatalf("premise: the backlog of %s with children include names as moved %+v, want %+v", ownerRoot, write.Moved, want)
		}
		for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
			if got := issue(t, rig.pool, key); record.InLegionsWork(got) || got.Status != "backlog" || got.DispatchStatus != "in_progress" {
				t.Fatalf("premise: %s after the counted backlog = phase %s status %s dispatch %s, want backlog counted while Dispatch shows in_progress",
					key, got.Phase, got.Status, got.DispatchStatus)
			}
		}
		tick(t, rig.pool, rig.admission, "refused-include-children-window")

		rig.refuseIncludeRow(ownerRoot, "LEGION-6 (in_progress)")
		gateMarkLog(t, rig, "after the refusal")
		for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
			if got := issue(t, rig.pool, key); !record.InLegionsWork(got) || got.Status != got.DispatchStatus || got.DispatchStatus != "in_progress" {
				t.Errorf("%s after the refused backlog = phase %s status %s dispatch %s, want it back in Legion's work at the in_progress Dispatch shows",
					key, got.Phase, got.Status, got.DispatchStatus)
			}
		}
		rig.assertRefusalTold(ownerRoot)
		tick(t, rig.pool, rig.admission, "refused-include-children-after")
		assertNoMemberGate(t, rig, stood)
	})
	t.Run("parent=include", func(t *testing.T) {
		t.Parallel()
		rig := seedOwnerTree(t, nil)
		for _, key := range []string{ownerGrandchild, ownerNephew, ownerChild, ownerSibling, ownerRoot} {
			rig.write(key, "backlog", "")
		}
		tick(t, rig.pool, rig.admission, "refused-include-parent-stopped")
		stopped := map[string]phase.Phase{}
		for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
			stopped[key] = issue(t, rig.pool, key).Phase
		}

		rig.controllerCall("refused-include-parent-todo", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument})
		want := []record.MovedStatus{{Issue: ownerRoot, Status: "in_progress"}}
		if write := rig.includeRow(ownerChild); write.Moved == nil || !reflect.DeepEqual(*write.Moved, want) {
			t.Fatalf("premise: the todo of %s with parent include names as moved %+v, want %+v", ownerChild, write.Moved, want)
		}
		for _, key := range []string{ownerRoot, ownerChild} {
			if got := issue(t, rig.pool, key); !record.InLegionsWork(got) || got.DispatchStatus != "backlog" {
				t.Fatalf("premise: %s after the counted todo = phase %s status %s dispatch %s, want it counted back in Legion's work while Dispatch shows backlog",
					key, got.Phase, got.Status, got.DispatchStatus)
			}
		}
		tick(t, rig.pool, rig.admission, "refused-include-parent-window")

		rig.refuseIncludeRow(ownerChild, "LEGION-1 (backlog)")
		gateMarkLog(t, rig, "after the refusal")
		for _, key := range append([]string{ownerRoot}, gateMarkMembers...) {
			got := issue(t, rig.pool, key)
			if record.InLegionsWork(got) || got.Status != got.DispatchStatus || got.DispatchStatus != "backlog" {
				t.Errorf("%s after the refused todo = phase %s status %s dispatch %s, want it out of Legion's work at the backlog Dispatch shows",
					key, got.Phase, got.Status, got.DispatchStatus)
			}
			if key != ownerRoot && got.Phase != stopped[key] {
				t.Errorf("%s after the refused todo stands in %s, want the %s it was stopped in", key, got.Phase, stopped[key])
			}
			if got.HoldsGate && key != ownerRoot {
				t.Errorf("%s after the refused todo holds its own gate, want no mark: it never ran as a root in Dispatch", key)
			}
		}
		rig.assertRefusalTold(ownerChild)
	})
}
