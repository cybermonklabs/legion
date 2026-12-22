package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// unreadableRead is a merge_read row of the rig's child, of the rig's generation, whose asker no
// build declares: a row a newer build wrote, which this build cannot read.
const unreadableRead = `{"issue":"` + waitChild + `","generation":3,"requester":"probe-unknown-word","request":"new work"}`

// mergeReadRow is a merge_read row of the child as stored.
type mergeReadRow struct {
	id        int64
	payload   string
	requester string
	attempts  int
	nextAt    time.Time
	lastError string
}

// mergeReadRows is every merge_read row of issue.
func (r *waitRig) mergeReadRows(issue string) []mergeReadRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, payload::text, coalesce(payload->>'requester', ''), attempts, next_at, last_error
		from outbox where issue = $1 and kind = 'merge_read' order by id`, issue)
	if err != nil {
		r.t.Fatalf("read the merge_read rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []mergeReadRow
	for rows.Next() {
		var row mergeReadRow
		if err := rows.Scan(&row.id, &row.payload, &row.requester, &row.attempts, &row.nextAt, &row.lastError); err != nil {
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

// standsUnchanged fails the test unless row is the child's one merge_read row, as it stood.
func (r *waitRig) standsUnchanged(row mergeReadRow) {
	r.t.Helper()
	if rows := r.mergeReadRows(waitChild); len(rows) != 1 || rows[0] != row {
		r.t.Fatalf("the merge_read rows of %s = %+v, want the unreadable row alone and unchanged, %+v", waitChild, rows, row)
	}
}

// refusedRefresh is a store whose refresh of a merge read changes nothing and answers that no row
// stood, as the guarded statement answers over a row this build cannot read.
type refusedRefresh struct{ record.Store }

func (refusedRefresh) RefreshMergeRead(context.Context, pgx.Tx, string, time.Time) (bool, error) {
	return false, nil
}

// A merge_read row this build cannot read stands: every door that reads the standing read keeps
// no request of it, takes nothing over, cancels nothing and starts no change past it.
func TestAMergeReadThisBuildCannotReadStands(t *testing.T) {
	t.Parallel()

	t.Run("a request of the controller whose merge the record answers waits behind it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		closedChild(t, rig, true)
		planted := rig.plantUnreadableRead()
		rig.fact(todoBy("controller", 2))
		rig.standsUnchanged(planted)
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
		rig.standsUnchanged(planted)
		if kept := rig.requests(waitChild); len(kept) != 0 {
			t.Fatalf("the requests of %s = %+v, want none kept of a read this build cannot read", waitChild, kept)
		}
	})
}

// A person's request that meets a standing merge_read row this build cannot read is kept as its
// own row, with its asker, its text and its person, whatever the refresh of that row answers. The
// row stands unchanged, nothing takes it over, the read's facts apply to nothing, and no change
// starts.
func TestAPersonsRequestIsKeptBesideAMergeReadThisBuildCannotRead(t *testing.T) {
	t.Parallel()
	for _, refresh := range []string{"the store's refresh", "a refused refresh"} {
		rigOf := func(t *testing.T) *waitRig {
			rig := newWaitRig(t, "")
			if refresh == "a refused refresh" {
				rig.engine = New(refusedRefresh{record.NewStore()}, rig.engine.cfg, nil, testCore)
				rig.apply = applyFacts(t, rig.pool, rig.engine)
			}
			return rig
		}
		// kept fails the test unless the child's one request row is fact's, asked by a person and
		// naming person, carried by no change, and no change started.
		kept := func(t *testing.T, rig *waitRig, fact intake.DispatchIssue, person string) {
			t.Helper()
			got := rig.requests(waitChild)
			if len(got) != 1 || got[0].role != record.RequesterPerson || got[0].person != person || got[0].text != RequestOf(fact).Text ||
				got[0].carriedBy != 0 || got[0].withdrawn != "" {
				t.Fatalf("the requests of %s = %+v, want one open row of a person's request naming %q with the text %q, carried by no change",
					waitChild, got, person, RequestOf(fact).Text)
			}
			if issue := rig.issue(waitChild); issue.NextChange != 0 {
				t.Fatalf("%s runs change %d, want none started past a read this build cannot read", waitChild, issue.NextChange)
			}
		}

		t.Run("a person's first todo, with "+refresh, func(t *testing.T) {
			t.Parallel()
			rig := rigOf(t)
			closedChild(t, rig, false)
			planted := rig.plantUnreadableRead()
			todo := todoBy("person", 2)
			rig.fact(todo)
			rig.standsUnchanged(planted)
			kept(t, rig, todo, "a-person")
		})

		t.Run("the operator's later todo, with "+refresh, func(t *testing.T) {
			t.Parallel()
			rig := rigOf(t)
			closedChild(t, rig, false)
			rig.fact(todoBy("controller", 2))
			rig.waitsOn(waitChild, claim.RoleController)
			if _, err := rig.pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{requester}', '"probe-unknown-word"')
				where issue = $1 and kind = 'merge_read'`, waitChild); err != nil {
				t.Fatalf("make the merge read of %s one this build cannot read: %v", waitChild, err)
			}
			standing := rig.mergeReadRows(waitChild)
			later := todoBy("operator", 3)
			rig.fact(later)
			rig.answered(waitChild, waitGeneration, mnwMerge)
			rig.fact(intake.MergeUnread{Issue: waitChild, Generation: waitGeneration, Cause: "no candidate answers"})
			rig.standsUnchanged(standing[0])
			kept(t, rig, later, "")
		})
	}
}
