package daemon

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// Once the root was closed and re-admitted, the reviewer's undelivered start is gone, so no older start
// starts the work again. The re-admission asks for one new read of the child's tasks, from which the
// reviewer starts: it queues no start by the child's phase, and so records nothing that the reviewer took.
func TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.complete(pathChild)
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after its tester's pass, want reviewing", pathChild, child.Phase)
	}
	if owed := reviewerStartRows(t, r); len(owed) == 0 {
		t.Fatalf("the tester's pass queued no start of %s's reviewer", pathChild)
	}
	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	closed := readIssue(t, r.pool, pathRoot)
	var mu sync.Mutex
	reads := map[string]int{}
	r.admission.UseTaskReader(func(key string) {
		mu.Lock()
		defer mu.Unlock()
		reads[key]++
	})
	applyFact(t, r.pool, "dispatch", "root-back-to-todo", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{Key: pathRoot, ResolvedRepo: closed.Repo,
		Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: closed.Title, Rank: closed.Rank, HandedOver: true}), r.engine, r.admission)
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after the re-admission of %s, want it still reviewing", pathChild, child.Phase, pathRoot)
	}
	mu.Lock()
	asked := reads[pathChild]
	mu.Unlock()
	starts := reviewerStartRows(t, r)
	var records int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1 and audience = 'holder' and agent = 'reviewer'`,
		pathChild).Scan(&records); err != nil {
		t.Fatalf("read the record of %s's reviewer: %v", pathChild, err)
	}
	if asked != 1 || len(starts) != 0 || records != 0 {
		t.Fatalf("the re-admission of %s asked for %d reads of %s's tasks (want 1) and left its reviewer %d starts (want 0) and %d records of what it took (want 0); its starts: %+v",
			pathRoot, asked, pathChild, len(starts), records, starts)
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
