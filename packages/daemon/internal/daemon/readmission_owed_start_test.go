package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A person closes a tree's root and sets it back to todo inside its linger while the child's
// reviewer start, which the tester's pass owed, is still queued and undelivered: no outbox has run
// it. The re-admission's promotion starts the child's running step again (admit's
// startMidPhaseMembers, workflow's StartPromotedWorker): the reviewer is handed its step at a new
// entry, whose start names the re-admission, and that entry writes the reviewer's own record of
// what it took (record.Store.BaselineAgentTold). The start owed before the re-admission does not
// stand in for it: it names no re-admission, and its entry's record went with the clear.
func TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredStartsTheReviewerAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.complete(pathChild)
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after its tester's pass, want reviewing", pathChild, child.Phase)
	}
	owed := reviewerStartRows(t, r)
	if len(owed) == 0 {
		t.Fatalf("the tester's pass queued no start of %s's reviewer", pathChild)
	}
	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	// The root closed with no merge in its record: a person's confirmation that its work never
	// merged is what lets the todo take today's re-admission.
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || !record.InWorkflow(*root) {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d back in the workflow", pathRoot, root, before.Generation+1)
	}
	var promoted []reviewerStartRow
	for _, row := range reviewerStartRows(t, r) {
		if row.id > owed[len(owed)-1].id && row.readmittedBy == pathRoot {
			promoted = append(promoted, row)
		}
	}
	var records int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1 and audience = 'holder' and agent = 'reviewer'`,
		pathChild).Scan(&records); err != nil {
		t.Fatalf("read the record of %s's reviewer: %v", pathChild, err)
	}
	if len(promoted) != 1 || records != 1 {
		t.Fatalf("after the re-admission of %s, %s's reviewer has %d starts naming it (want 1) and %d records of what it took (want 1); its starts: %+v",
			pathRoot, pathChild, len(promoted), records, reviewerStartRows(t, r))
	}
}

// reviewerStartRow is one supervise start of the reviewer of the rig's child the outbox holds: its
// row, and the issue whose re-admission it names ("" for none).
type reviewerStartRow struct {
	id           int64
	readmittedBy string
}

// reviewerStartRows is every supervise start of the reviewer of the rig's child the outbox holds,
// oldest first.
func reviewerStartRows(t *testing.T, r *newsPathRig) []reviewerStartRow {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'reviewer' order by id`, pathChild)
	if err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	defer rows.Close()
	var starts []reviewerStartRow
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("read a reviewer start of %s: %v", pathChild, err)
		}
		var start struct {
			Readmission *struct {
				Issue string `json:"issue"`
			} `json:"readmission"`
		}
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode reviewer start row %d of %s: %v", id, pathChild, err)
		}
		row := reviewerStartRow{id: id}
		if start.Readmission != nil {
			row.readmittedBy = start.Readmission.Issue
		}
		starts = append(starts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	return starts
}
