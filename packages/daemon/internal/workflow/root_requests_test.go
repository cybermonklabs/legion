package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// readmitRoot leaves key done and writes its re-admission as admit's readmit writes it: the next
// generation at admitted with the status todo, its linger and hold cleared, and the facts of its
// tree's generation cleared (Engine.ClearTreeGeneration).
func readmitRoot(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	leaveAs(t, pool, engine, key, "done")
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		issue.Generation++
		issue.Hold, issue.LingerUntil = nil, nil
		issue.Status, issue.DispatchStatus = "todo", "todo"
		if _, err := recordtest.SeedAt(ctx, tx, engine.store, issue, phase.Admitted); err != nil {
			return err
		}
		return engine.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation-1)
	})
}

// close_root is the tree root's architect's request on its root: the route judges the architect and
// reads the root before the fact lock (api's rootArchitectOf), and the root can leave and be
// admitted again at its next generation before the fact applies. The fact judges the generation its
// route read again (Engine.Apply): a close of the run that is over is refused, unspent, and closes
// nothing of the run that stands. The control is the same request with no re-admission between,
// and it acts.
func TestARootArchitectsRequestIsJudgedOnTheRecordItsFactReads(t *testing.T) {
	t.Parallel()
	for _, readmitted := range []bool{false, true} {
		name := "control: the request of the run its route read"
		if readmitted {
			name = "the root left and was admitted again at its next generation before the fact"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			read := stepRoot(t, pool, phase.Admitted)
			fact := intake.CloseRoot{Issue: read.Key, Reason: "a person decided no change",
				By: claim.Token(treeRoleToken(t, read.Key, claim.RoleArchitect)), Generation: read.Generation}
			if readmitted {
				readmitRoot(t, pool, engine, read.Key)
			}
			before := standingOf(t, pool, engine, read.Key, false)
			result := applyFacts(t, pool, engine)("request", fact)
			if !readmitted {
				if result.Refusal != nil || issueOf(t, pool, engine, read.Key).Phase != phase.Done {
					t.Fatalf("the close_root = %+v, want it to act", result.Refusal)
				}
				return
			}
			want := fact.StaleGeneration(read.Generation + 1)
			if !reflect.DeepEqual(result.Refusal, want) || !result.Unspent {
				t.Fatalf("the close_root = %+v (unspent %v), want the refusal %+v, unspent", result.Refusal, result.Unspent, want)
			}
			if now := standingOf(t, pool, engine, read.Key, false); !reflect.DeepEqual(now, before) {
				t.Fatalf("the refused close_root changed %s:\n before %+v\n after  %+v", read.Key, before, now)
			}
		})
	}
}
