package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tester's red tests of INFRA-4730 at a5d08d0d for (m) and (n) of test handoff v8, which the
// architect ruled defects (dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024),
// under the names that ruling gives them.

// irrRow is one outbox row with its payload decoded whole, its fence kept.
type irrRow struct {
	id      int64
	kind    record.OutboxKind
	issue   string
	payload record.OutboxPayload
}

// irrLastID is the id of the newest outbox row, 0 for none.
func irrLastID(t *testing.T, rig *ownerRig) int64 {
	t.Helper()
	var id int64
	if err := rig.pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox id: %v", err)
	}
	return id
}

// irrRowsAfter is every outbox row (state lane and step records aside) whose id is above after.
func irrRowsAfter(t *testing.T, rig *ownerRig, after int64) []irrRow {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `select id, kind, issue, payload from outbox where id > $1 and `+notStateRows+` order by id`, after)
	if err != nil {
		t.Fatalf("read the outbox after %d: %v", after, err)
	}
	defer rows.Close()
	var out []irrRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan an outbox row: %v", err)
		}
		if row.Kind == record.OutboxKindStepRecord {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		out = append(out, irrRow{id: row.ID, kind: row.Kind, issue: row.Issue, payload: payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox: %v", err)
	}
	return out
}

// irrDescribe is row as one log line.
func irrDescribe(row irrRow) string {
	switch value := row.payload.(type) {
	case record.SuperviseRequest:
		return fmt.Sprintf("#%d %s %s op=%s role=%s gen=%d entry=%d phase=%s", row.id, row.kind, row.issue, value.Op, value.Role, value.Generation, value.Entry, value.Phase)
	case record.IssueSuspend:
		return fmt.Sprintf("#%d %s %s gen=%d entry=%d", row.id, row.kind, row.issue, value.Generation, value.Entry)
	case record.StatusWrite:
		return fmt.Sprintf("#%d %s %s status=%s observed=%s gen=%d entry=%d moved=%v", row.id, row.kind, row.issue, value.Status, value.ObservedStatus, value.Generation, value.Entry, value.Moved != nil)
	}
	return fmt.Sprintf("#%d %s %s", row.id, row.kind, row.issue)
}

// irrActs says whether row is an effect that stops or takes away something of its issue's run: a
// supervise request that stops a claim (record.SuperviseRequest.Stops), a pod's suspension, an
// issue's release, or its retention end.
func irrActs(row irrRow) bool {
	switch value := row.payload.(type) {
	case record.SuperviseRequest:
		return value.Stops()
	case record.IssueSuspend, record.IssueRelease, record.RetentionEnd:
		return true
	}
	return false
}

// irrFence is key's fence as the store holds it now (record.ReadFence).
func irrFence(t *testing.T, rig *ownerRig, key string) record.Fence {
	t.Helper()
	var fence record.Fence
	inTx(t, rig.pool, func(tx pgx.Tx) {
		var err error
		if fence, err = record.ReadFence(context.Background(), tx, record.NewStore(), key, false); err != nil {
			t.Fatalf("read the fence of %s: %v", key, err)
		}
	})
	return fence
}

// irrIncludeRowID is the id of key's status row that names issues its option moves.
func irrIncludeRowID(t *testing.T, rig *ownerRig, key string) int64 {
	t.Helper()
	var id int64
	if err := rig.pool.QueryRow(context.Background(), `select id from outbox where kind = $1 and issue = $2 and payload ? 'moved'`,
		string(record.OutboxKindDispatchStatus), key).Scan(&id); err != nil {
		t.Fatalf("read the id of the include row of %s: %v", key, err)
	}
	return id
}

// (m) of the tester's test handoff v8, ruled a defect in
// dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024: an include row that Dispatch
// refuses for good undoes the named issue's count too, back to its status in Dispatch, in the fact
// that takes back the moved issues' counts. The outbox settles the moved issues at a
// refusal for good (settleMoved: Dispatch moved none, so each reads unmoved and is undone), while
// the refused write's own issue keeps the status the record counted (finishRefused,
// statusWriteRefused: "the issue keeps the status it has while the daemon's own record reads
// %s"). Ruling 6ec85067 item 1: "Then no pass reads a child in work under a root that is out of
// work, and readPass marks nothing." This applies the settle fact exactly as settleMoved applies it
// for the controller's backlog with children include on LEGION-1 that Dispatch refused for good,
// finishes the row, runs a pass, and holds the ruling's check (assertNoMemberGate) and the R24
// shape of the record.
func TestBR7DAnIncludeBacklogRefusedForGoodLeavesNoMemberInWorkUnderARootOutOfWork(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	stood := gateMarkPhases(t, rig)
	rig.controllerCall("irrd-children-backlog", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument})
	write := rig.includeRow(ownerRoot)
	id := irrIncludeRowID(t, rig, ownerRoot)
	fact := intake.MovedSettled{Issue: ownerRoot, Row: id, Undo: *write.Moved}
	if result, err := intake.ApplyFact(context.Background(), rig.pool, "outbox", fmt.Sprintf("status-moved:%s:%d", ownerRoot, id), fact,
		rig.engine, rig.admission); err != nil || result.Refusal != nil {
		t.Fatalf("apply the settle of the moved issues: %+v, %v", result.Refusal, err)
	}
	rig.deliverStatusWrites(ownerRoot)
	gateMarkLog(t, rig, "after the refusal for good")
	tick(t, rig.pool, rig.admission, "irrd-after")
	gateMarkLog(t, rig, "after the pass")
	root := issue(t, rig.pool, ownerRoot)
	for _, key := range gateMarkMembers {
		got := issue(t, rig.pool, key)
		if record.InLegionsWork(got) && !record.InLegionsWork(root) {
			t.Errorf("%s stands in Legion's work (%s, %s) under %s, which the record counts out of work (%s, %s; Dispatch %s) after the refusal for good",
				key, got.Phase, got.Status, ownerRoot, root.Phase, root.Status, root.DispatchStatus)
		}
	}
	assertNoMemberGate(t, rig, stood)
}

// (n) of the tester's test handoff v8, ruled a defect in
// dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024: the return of an issue in
// awaiting_children raises its phase entry and keeps its held start. A person's stop and return of
// LEGION-2, which stands in awaiting_children, with no include write.
// R20: "The return raises the entry as a move back raises one, and the daemon checks the entry
// where each completion and each queued effect commits, so each one of the entry before the stop
// is refused: a stop, a close status and a cleanup among them". Each stop and pod suspension the
// person's stop queued must be late at LEGION-2's fence after the return, and LEGION-2 must stand
// in awaiting_children again with the start it held.
func TestBR7AControlAPersonsStopAndReturnOfAnIssueInAwaitingChildrenLeavesNoStopCurrent(t *testing.T) {
	t.Parallel()
	rig := seedOwnerTree(t, nil)
	before := issue(t, rig.pool, ownerChild)
	t.Logf("%s before: phase %s status %s fence %+v", ownerChild, before.Phase, before.Status, irrFence(t, rig, ownerChild))
	if before.Phase != phase.AwaitingChildren || before.ChildrenWait == nil {
		t.Fatalf("premise: %s stands in %s with held start %+v, want awaiting_children holding a start", ownerChild, before.Phase, before.ChildrenWait)
	}
	call := irrLastID(t, rig)
	rig.write(ownerChild, "backlog", "")
	stopped := irrLastID(t, rig)
	rig.write(ownerChild, "in_progress", "")
	got := issue(t, rig.pool, ownerChild)
	fence := irrFence(t, rig, ownerChild)
	t.Logf("%s after the person's stop and return: phase %s status %s fence %+v", ownerChild, got.Phase, got.Status, fence)
	acts := 0
	for _, row := range irrRowsAfter(t, rig, call) {
		t.Logf("queued: %s", irrDescribe(row))
		if row.id > stopped || row.issue != ownerChild || !irrActs(row) {
			continue
		}
		acts++
		if !record.LateAt(fence, row.payload) {
			t.Errorf("%s stands at %+v after the person's return, and the stop's %s is not late there", ownerChild, fence, irrDescribe(row))
		}
	}
	if acts == 0 {
		t.Errorf("premise: the person's stop of %s queued no stop, pod suspension, release or retention end", ownerChild)
	}
	// Ruling efdda221 (n): the return "keeps its held start".
	if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != before.ChildrenWait.Start || got.ChildrenWait.Task != before.ChildrenWait.Task {
		t.Errorf("%s after the return stands in %s with held start %+v, want awaiting_children with the held start it had before the stop, %+v",
			ownerChild, got.Phase, got.ChildrenWait, before.ChildrenWait)
	}
}
