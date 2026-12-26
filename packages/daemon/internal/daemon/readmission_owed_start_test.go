package daemon

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredStartsTheReviewerAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, pathMember{key: pathRoot, at: phase.Implementing},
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
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	var promoted []reviewerStartRow
	for _, row := range reviewerStartRows(t, r) {
		if row.id > owed[len(owed)-1].id && row.readmittedBy == pathRoot {
			promoted = append(promoted, row)
		}
	}
	if len(promoted) != 1 {
		t.Fatalf("after the re-admission of %s, %s's reviewer has %d starts naming it, want 1; its starts: %+v",
			pathRoot, pathChild, len(promoted), reviewerStartRows(t, r))
	}
}

type reviewerStartRow struct {
	id           int64
	readmittedBy string
}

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

var newsModelStepsBefore = []stepplan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"},
	{Role: "acceptance", Key: "owner"}}

func (r *newsPathRig) statusEvent(key, status string) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated",
		Status: status, Title: issue.Title, Rank: issue.Rank, HandedOver: true}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("status-%s-%s-%d", key, status, fact.Seq), fact, r.engine, r.admission)
}
