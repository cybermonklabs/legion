package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// seedStaleWait records key as the root of a tree of its own in testing, whose tester's run
// declared a wait and then ended with the wait still open: a stale wait, which record.WaitEndCause
// ends as "run ended" at the next settlement that reads it.
func seedStaleWait(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	run := seedEntry(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 1}, stepClock)
	if run.Mark != record.RunOpen {
		t.Fatalf("the tester's run of %s = %+v, want it open, so it can declare a wait", key, run)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		wait := record.RunWait{ID: "wait-" + key, WaitingOn: "the remote check", WakeAt: stepClock.Add(time.Hour), DeclaredAt: stepClock,
			Session: "ses", TakenEntry: 1}
		if err := records.PutRunWait(t.Context(), tx, run.Ref, run.Claim, wait); err != nil {
			return err
		}
		_, _, err := records.EndRun(t.Context(), tx, run.Ref, "")
		return err
	})
}

// standingWaits counts the declared waits of key's runs that have no recorded end.
func standingWaits(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var standing int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts
		where issue = $1 and declared_wait is not null and not (declared_wait ? 'endedAt')`, key).Scan(&standing); err != nil {
		t.Fatalf("count the standing waits of %s: %v", key, err)
	}
	return standing
}

// A fact's settlement (WaitReconciler) ends the stale waits of the trees it holds and of no other.
// A shared fact of tree A reads A's waits alone (record.Store.WaitingRunsOfTrees), so it ends A's
// stale wait, leaves B's standing and commits under A's key; an exclusive fact reads every wait of
// the project and ends B's too. The control is the settlement that reads every wait of the project
// whatever its fact holds (WaitingRuns in place of waitingRuns): under A's key the read fence
// refuses that read (treelock.ProjectRead), the fact runs again exclusive, and B's wait ends with
// A's, so the shared fact took two scopes and left no wait standing in B.
func TestASharedFactSettlesTheWaitsOfItsOwnTreesAlone(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	const treeA, treeB = "LEGION-501", "LEGION-502"
	pool := migratedPool(t)
	seedStaleWait(t, pool, treeA)
	seedStaleWait(t, pool, treeB)
	if a, b := standingWaits(t, pool, treeA), standingWaits(t, pool, treeB); a != 1 || b != 1 {
		t.Fatalf("the seed left %d waits standing in %s and %d in %s, want one in each", a, treeA, b, treeB)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	kinds := heldScopes(t)
	settle := func(id string, fact intake.Fact) {
		t.Helper()
		*kinds = nil
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", id, fact, WaitReconciler{Engine: engine}); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}

	settle("news-of-a", intake.WaitNews{Issue: treeA, Session: "ses", ID: "wait-" + treeA})
	if !slices.Equal(*kinds, []treelock.Kind{treelock.KindTrees}) {
		t.Fatalf("the fact of %s took %v, want one take of its tree", treeA, *kinds)
	}
	if a, b := standingWaits(t, pool, treeA), standingWaits(t, pool, treeB); a != 0 || b != 1 {
		t.Fatalf("after the fact of %s, %d waits stand in %s and %d in %s; want %s's ended and %s's standing",
			treeA, a, treeA, b, treeB, treeA, treeB)
	}

	settle("tick", intake.ControllerTick{})
	if !slices.Equal(*kinds, []treelock.Kind{treelock.KindExclusive}) {
		t.Fatalf("the tick took %v, want one exclusive take", *kinds)
	}
	if b := standingWaits(t, pool, treeB); b != 0 {
		t.Fatalf("after the exclusive fact, %d waits stand in %s, want none", b, treeB)
	}
}
