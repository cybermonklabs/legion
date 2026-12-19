package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// unreadableRead is a merge_read row of the rig's child, of the rig's generation, whose asker no
// build declares: a row a newer build wrote, which this build cannot read.
const unreadableRead = `{"issue":"` + waitChild + `","generation":3,"requester":"probe-unknown-word","request":"new work"}`

// mergeReadRow is a merge_read row of the child as a door reading its standing read could change
// it: delete it, write a later asker and text over it, or retry it. The refresh every event of a
// waiting issue asks of the row (record.Store.RefreshMergeRead) is the statement's own to guard,
// so its progress and due time are not compared here.
type mergeReadRow struct {
	id        int64
	requester string
	request   string
	attempts  int
	lastError string
}

// mergeReadRows is every merge_read row of issue.
func (r *waitRig) mergeReadRows(issue string) []mergeReadRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, coalesce(payload->>'requester', ''), coalesce(payload->>'request', ''), attempts, last_error
		from outbox where issue = $1 and kind = 'merge_read' order by id`, issue)
	if err != nil {
		r.t.Fatalf("read the merge_read rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []mergeReadRow
	for rows.Next() {
		var row mergeReadRow
		if err := rows.Scan(&row.id, &row.requester, &row.request, &row.attempts, &row.lastError); err != nil {
			r.t.Fatalf("scan a merge_read row of %s: %v", issue, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the merge_read rows of %s: %v", issue, err)
	}
	return read
}

// plantUnreadableRead stores unreadableRead as the child's merge_read row and answers it.
func (r *waitRig) plantUnreadableRead() mergeReadRow {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('merge_read', $1, $2::jsonb, 0, $3, '')`, waitChild, unreadableRead, r.now); err != nil {
		r.t.Fatalf("plant the unreadable merge read of %s: %v", waitChild, err)
	}
	rows := r.mergeReadRows(waitChild)
	if len(rows) != 1 {
		r.t.Fatalf("%s holds %d merge_read rows after the plant, want 1", waitChild, len(rows))
	}
	return rows[0]
}

// A merge_read row this build cannot read stands: every door that reads the standing read keeps
// no request of it, takes nothing over, cancels nothing and starts no change past it, and a fact of
// the read applies to nothing.
func TestAMergeReadThisBuildCannotReadStands(t *testing.T) {
	t.Parallel()

	t.Run("a request whose merge the record answers waits behind it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, true)
		planted := rig.plantUnreadableRead()
		rig.fact(todoBy("controller", 2))
		if rows := rig.mergeReadRows(waitChild); len(rows) != 1 || rows[0] != planted {
			t.Fatalf("the merge_read rows of %s after the request = %+v, want the unreadable row alone and unchanged, %+v", waitChild, rows, planted)
		}
		if got := rig.issue(waitChild); got.Generation != waitGeneration || got.Phase != phase.Done || got.NextChange != 0 {
			t.Fatalf("%s stands at generation %d in %s with change %d, want generation %d at done with no change: the request waits behind the read",
				waitChild, got.Generation, got.Phase, got.NextChange, waitGeneration)
		}
		if kept := rig.requests(waitChild); len(kept) != 0 {
			t.Fatalf("the requests of %s = %+v, want none kept of a read this build cannot read", waitChild, kept)
		}
	})

	t.Run("a person's move out of todo ends nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		planted := rig.plantUnreadableRead()
		backlog := todoBy("person", 2)
		backlog.Status = "backlog"
		rig.fact(backlog)
		if rows := rig.mergeReadRows(waitChild); len(rows) != 1 || rows[0] != planted {
			t.Fatalf("the merge_read rows of %s after the move = %+v, want the unreadable row alone and unchanged, %+v", waitChild, rows, planted)
		}
		if kept := rig.requests(waitChild); len(kept) != 0 {
			t.Fatalf("the requests of %s = %+v, want none kept of a read this build cannot read", waitChild, kept)
		}
	})

	t.Run("a later request takes nothing over and the read's facts apply to nothing", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, false)
		rig.fact(todoBy("controller", 2))
		rig.waitsOn(waitChild, claim.RoleController)
		if _, err := rig.pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{requester}', '"probe-unknown-word"')
			where issue = $1 and kind = 'merge_read'`, waitChild); err != nil {
			t.Fatalf("make the merge read of %s one this build cannot read: %v", waitChild, err)
		}
		standing := rig.mergeReadRows(waitChild)
		rig.fact(todoBy("operator", 3))
		rig.answered(waitChild, waitGeneration, mnwMerge)
		rig.fact(intake.MergeUnread{Issue: waitChild, Generation: waitGeneration, Cause: "no candidate answers"})
		rows := rig.mergeReadRows(waitChild)
		if len(rows) != 1 || rows[0] != standing[0] {
			t.Fatalf("the merge_read rows of %s after the later request = %+v, want the unreadable row alone and unchanged, %+v", waitChild, rows, standing)
		}
		if kept := rig.requests(waitChild); len(kept) != 0 {
			t.Fatalf("the requests of %s = %+v, want none: the read's fact starts no change and the later request keeps none", waitChild, kept)
		}
		if got := rig.issue(waitChild); got.NextChange != 0 {
			t.Fatalf("%s runs change %d, want none started by a fact of a read this build cannot read", waitChild, got.NextChange)
		}
	})
}
