package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A cue of an issue writes onto the steps of other trees that rest on it (its leave, its document's
// review, its request's close): each writes a row of the step's issue, as the cue's pending-basis
// seed or notice does. A scope that names the steps resting on the issue, on its document and on its
// request (treelock.Scope.Resting) holds their trees, read before the take, and each write commits on
// the first attempt; a scope of the issue alone has the write refused (LGT01). A step that starts
// resting after the take is of a tree the take does not hold, and its write is refused too, so the
// cue runs again exclusive. Control: a take that does not read the resting steps refuses the first.
func TestACuesScopeHoldsTheTreesOfTheStepsRestingOnIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'the ancestor', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-50', 'LEGION-50', 'LEGION', 'a root resting on it', 'planning', 1, 'in_progress', 'B', 1),
		('LEGION-60', 'LEGION-60', 'LEGION', 'a root on its document', 'planning', 1, 'in_progress', 'C', 1),
		('LEGION-70', 'LEGION-70', 'LEGION', 'a root pending on its request', 'planning', 1, 'in_progress', 'D', 1),
		('LEGION-80', 'LEGION-80', 'LEGION', 'a root resting later', 'planning', 1, 'in_progress', 'E', 1)`,
		`insert into design_gates (issue, artifact_id, latest_version, step, basis_issue, rests_on) values
		('LEGION-50', 'artifact-50', 1, 'spec', 'LEGION-1', array['LEGION-1'])`,
		`insert into design_gates (issue, artifact_id, latest_version, step, basis_artifact_id) values ('LEGION-60', 'artifact-60', 1, 'spec', 'doc-1')`,
		`insert into design_gates (issue, artifact_id, latest_version, step, basis_pending_ask) values ('LEGION-70', 'artifact-70', 1, 'spec', 'ask-1')`)
	cue := func(scope treelock.Scope, issue string, between func()) error {
		var first error
		tries := 0
		if err := TransactScoped(ctx, st.Pool(), "a cue of LEGION-1", scope, func(ctx context.Context, tx pgx.Tx) error {
			if tries++; tries > 1 {
				return nil
			}
			if between != nil {
				between()
			}
			_, first = tx.Exec(ctx, `update issues set title = 'told of its ancestor' where key = $1`, issue)
			return first
		}); err != nil {
			t.Fatal(err)
		}
		return first
	}
	resting := treelock.Scope{Kind: treelock.KindTrees, Issues: []string{"LEGION-1"},
		Resting: &treelock.RestingRef{Issues: []string{"LEGION-1"}, Artifacts: []string{"doc-1"}, Asks: []string{"ask-1"}}}
	for _, issue := range []string{"LEGION-50", "LEGION-60", "LEGION-70"} {
		if err := cue(resting, issue, nil); err != nil {
			t.Fatalf("the cue's write of %s under a scope naming the steps resting on LEGION-1: %v, want it on the first attempt", issue, err)
		}
	}
	refused := func(err error) bool {
		var pgerr *pgconn.PgError
		return errors.As(err, &pgerr) && pgerr.Code == "LGT01"
	}
	if err := cue(treelock.ForIssues("LEGION-1"), "LEGION-50", nil); !refused(err) {
		t.Fatalf("the cue's write of LEGION-50 under LEGION-1's key alone: %v, want LGT01", err)
	}
	later := func() {
		execAll(t, st, `insert into design_gates (issue, artifact_id, latest_version, step, basis_issue, rests_on) values
			('LEGION-80', 'artifact-80', 1, 'spec', 'LEGION-1', array['LEGION-1'])`)
	}
	if err := cue(resting, "LEGION-80", later); !refused(err) {
		t.Fatalf("the cue's write of LEGION-80, which rests on LEGION-1 only after the take: %v, want LGT01", err)
	}
}
