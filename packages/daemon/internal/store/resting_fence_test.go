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

// A step's write that makes it rest on an ancestor holds that ancestor's key: under a shared scope
// of the step's own tree alone, the write is refused (LGT01); holding the ancestor's tree too, or,
// for an ancestor with no record, the ancestor's own issue key, it passes. Control: with the
// design_gates rule taken out of legion_tree_fence, the first write passes.
func TestARestingWriteWithoutItsAncestorsKeyIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'a root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-9', 'LEGION-9', 'LEGION', 'the ancestor', 'implementing', 1, 'in_progress', 'B', 1)`); err != nil {
		t.Fatal(err)
	}
	rest := func(scope treelock.Scope, ancestor string) error {
		var first error
		attempt := 0
		err := TransactScoped(ctx, pool, "a registration resting on "+ancestor, scope, func(ctx context.Context, tx pgx.Tx) error {
			if attempt++; attempt > 1 {
				return errors.New("ran again")
			}
			_, err := tx.Exec(ctx, `insert into design_gates (issue, artifact_id, latest_version, step, basis_issue, rests_on)
				values ('LEGION-1', 'artifact-'||$1::text, 1, 'spec', $1::text, array[$1::text])`, ancestor)
			first = err
			return err
		})
		if first != nil {
			return first
		}
		return err
	}
	isFence := func(err error) bool {
		var pgerr *pgconn.PgError
		return errors.As(err, &pgerr) && pgerr.Code == "LGT01"
	}
	if err := rest(treelock.ForTrees("LEGION-1"), "LEGION-9"); !isFence(err) {
		t.Fatalf("a write resting on LEGION-9 holding only LEGION-1's key: %v, want LGT01", err)
	}
	if err := rest(treelock.ForTrees("LEGION-1", "LEGION-9"), "LEGION-9"); err != nil {
		t.Fatalf("a write resting on LEGION-9 holding its tree's key: %v, want it to pass", err)
	}
	if _, err := pool.Exec(ctx, `delete from design_gates`); err != nil {
		t.Fatal(err)
	}
	if err := rest(treelock.ForTrees("LEGION-1"), "OTHER-5"); !isFence(err) {
		t.Fatalf("a write resting on the unrecorded OTHER-5 without its issue key: %v, want LGT01", err)
	}
	if err := rest(treelock.Scope{Kind: treelock.KindTrees, Trees: []string{"LEGION-1"}, IssueKeys: []string{"OTHER-5"}}, "OTHER-5"); err != nil {
		t.Fatalf("a write resting on the unrecorded OTHER-5 holding its issue key: %v, want it to pass", err)
	}
}
