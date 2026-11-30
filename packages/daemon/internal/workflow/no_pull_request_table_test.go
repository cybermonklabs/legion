package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// todaysRetroEnds signs off key's default acceptance, the last step of a run with no plan rows,
// runs put between that pass and the retro's end, then completes the retro.
func todaysRetroEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, put func()) {
	t.Helper()
	if result := signsOff(t, pool, engine, key); result.Refusal != nil {
		t.Fatalf("the owner's sign-off was refused: %+v", result.Refusal)
	}
	if got := issueAt(t, pool, key); got != phase.Retro {
		t.Fatalf("%s after the sign-off stands in %s, want retro", key, got)
	}
	put()
	move(t, pool, engine, key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
}

// A run with no plan rows walks today's line, and its retro's end moves by the same decision a
// run with plan rows does: whether the issue had a pull request record when its task's last step,
// the default acceptance, passed (storeMergeDecision, retroDecision). A record absent then gives
// done, with no merger and no production check, also where a merged record is put during its
// retro, as for a record a rename collision removed; a record present then gives merging. The
// table of a run with no plan rows (todaysTable) holds the retro's two exits, one for each
// decision. The control is the decision read from the record at the move (`HasPullRequest: pr !=
// nil`), which takes the first row's merged record for the task's merge: the issue moves to
// merging, or to done with the production check of that merge (testEngine's deployment checks in
// production).
func TestAWalkWithNoPlanRowsAndNoPullRequestRecordEndsAtItsRetro(t *testing.T) {
	t.Parallel()
	t.Run("no record when its last step passed, a merged one put during its retro: done", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		dropPullRequest(t, pool, root.Key)
		todaysRetroEnds(t, pool, engine, root.Key, func() { putPullRequest(t, pool, root.Key, record.PullRequestMerged) })
		if got := issueAt(t, pool, root.Key); got != phase.Done {
			t.Fatalf("%s after its retro stands in %s, want done", root.Key, got)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
			t.Fatalf("%s's retro wrote %d starts of the merger, want none", root.Key, len(starts))
		}
		if check := productionCheck(t, pool, root.Key); check != nil {
			t.Fatalf("%s holds the production check %+v, want none", root.Key, check)
		}
	})

	t.Run("a record when its last step passed: merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		todaysRetroEnds(t, pool, engine, root.Key, func() {})
		if got := issueAt(t, pool, root.Key); got != phase.Merging {
			t.Fatalf("%s after its retro stands in %s, want merging", root.Key, got)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 1 {
			t.Fatalf("%s's retro wrote %d starts of the merger, want one", root.Key, len(starts))
		}
	})
}
