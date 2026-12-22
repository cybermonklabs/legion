package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestRetroEndRearmsTheEnvironmentAndTheGoverningTree(t *testing.T) {
	t.Parallel()
	const source, child, receiving = "LEGION-208", "LEGION-209", "LEGION-210"
	for _, moved := range []bool{false, true} {
		name := "ordinary child readmitted as its own root"
		if moved {
			name = "managed away before the worker joins"
		}
		t.Run(name, func(t *testing.T) {
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.member(t, child, source, phase.Admitted, 43)
			r.runTo(t, child, phase.Implementing)
			r.person(t, child, "done")
			if row, found := runRetroOf(t, r.pool, child, 3); !found || !row.open() {
				t.Fatalf("the child has no open retro after close: %+v", row)
			}
			roots := []string{source}
			if moved {
				seedAt(t, r.pool, stepRootOf(t, r.pool, receiving, phase.Done), phase.Done)
				if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := record.NewStore().PutIssueManager(ctx, tx, child, record.Manager{
						Tree: receiving, ManagedAway: true, Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93",
					}); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `update issues set parent = $2 where key = $1`, child, receiving)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				roots = append(roots, receiving)
			}
			// Establish the state the linger leaves while it is still waiting for its last retro.
			r.at(2 * time.Hour)
			for _, root := range roots {
				if _, err := r.pool.Exec(t.Context(), `update issues set phase='done', issue_state='done', status='backlog', dispatch_status='backlog', linger_until=$2 where key=$1`, root, retroOpened.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				_, err := intake.ApplyFact(t.Context(), testpg.ForProject(r.pool), "outbox", LingerEventID(root, 1),
					intake.LingerExpired{Issue: root, Generation: 1}, r.engine, admissionStub{})
				if err != nil {
					t.Fatalf("expire %s's linger: %v", root, err)
				}
			}

			mark := r.mark(t)
			if moved {
				if result := r.report(t, child, 3); result.Refusal != nil {
					t.Fatalf("report the moved child's retro: %+v", result.Refusal)
				}
			} else {
				r.readmits(t, child)
			}
			ended, found := runRetroOf(t, r.pool, child, 3)
			if !found || ended.ended == nil {
				t.Fatalf("the retro was not ended: %+v", ended)
			}
			r.at(4 * time.Hour)
			for _, root := range roots {
				rows := rowsSince(t, r.pool, root, string(record.OutboxKindLingerClose), mark)
				if len(rows) != 1 {
					t.Errorf("%s has %d new deferred linger closes, want one after its retro ended", root, len(rows))
					continue
				}
				var queued record.LingerClose
				if err := json.Unmarshal(rows[0].payload, &queued); err != nil || queued.RetrosEnded == nil || !queued.RetrosEnded.Equal(*ended.ended) {
					t.Fatalf("%s's deferred close = %s (%v), want the exact retro end %s", root, rows[0].payload, err, ended.ended)
				}
				due := r.mark(t)
				_, err := intake.ApplyFact(t.Context(), testpg.ForProject(r.pool), "outbox", LingerAfterRetrosEventID(root, 1, *queued.RetrosEnded),
					intake.LingerExpired{Issue: root, Generation: 1, RetrosEnded: queued.RetrosEnded}, r.engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply %s's deferred close: %v", root, err)
				}
				rowsToClose := supervisesSince(t, r.pool, root, due)
				if !slices.ContainsFunc(rowsToClose, func(row record.SuperviseRequest) bool { return row.Op == "tree_close" && row.Tree == root }) {
					t.Errorf("%s has no close row that can reserve its physical cleanup: %+v", root, rowsToClose)
				}
			}
		})
	}
}
