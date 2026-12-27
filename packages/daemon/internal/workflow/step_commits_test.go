package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func commitOf(commit *string) string {
	if commit == nil {
		return ""
	}
	return *commit
}

func runRecords(t *testing.T, pool *pgxpool.Pool, place int, starts int64) (start, end *record.StepRecord) {
	t.Helper()
	id := StepID("LEGION-208", 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: place}, starts)
	for _, write := range stepWrites(t, pool, "LEGION-208") {
		if write.ID != id {
			continue
		}
		switch {
		case isStart(write):
			start = &write
		case isEnd(write):
			end = &write
		}
	}
	return start, end
}

func stepRun(t *testing.T, pool *pgxpool.Pool, key string, place int) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, found, err = record.NewStore().LatestRun(t.Context(), tx, key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: place})
		return err
	})
	if !found {
		t.Fatalf("step %d of %s has no stored run", place, key)
	}
	return run
}

func TestAPlannerBeforeAnyPullRequestNamesNoStartCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")

	start, _ := runRecords(t, pool, 1, 1)
	if start == nil || start.StartCommit != nil {
		t.Fatalf("the start of the planner's run = %+v, want one naming no start commit", start)
	}

	t.Run("a step that starts with an open pull request keeps its head and sends none", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		firstStep(t, pool, returnEngine(), root.Key)
		start, _ := runRecords(t, pool, 1, 1)
		if start == nil || start.StartCommit != nil {
			t.Fatalf("the start of the planner's run with pull request #42 open = %+v, want one naming no start commit", start)
		}
		if run := stepRun(t, pool, root.Key, 1); run.StartCommit != "head" || run.ObservedStartCommit != "" {
			t.Fatalf("the planner's run holds start %q and observed start %q, want the pull request's head and no observation", run.StartCommit, run.ObservedStartCommit)
		}
	})
}

func TestARunNamesItsStepsCommits(t *testing.T) {
	t.Parallel()
	const ended = "3333333333333333333333333333333333333333"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	firstStep(t, pool, engine, root.Key)

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, HandoffCommit: ended})

	_, end := runRecords(t, pool, 1, 1)
	if end == nil || commitOf(end.EndCommit) != ended {
		t.Fatalf("the end of the implementer's run = %+v, want it at %s, the commit its completion reports", end, ended)
	}
	start, _ := runRecords(t, pool, 2, 1)
	if start == nil || start.StartCommit != nil {
		t.Fatalf("the start of the reviewer's run = %+v, want one naming no start commit: the pull request's head is not an observation", start)
	}
	if run := stepRun(t, pool, root.Key, 2); run.StartCommit != "head" {
		t.Fatalf("the reviewer's run holds start %q, want head, the pull request's head", run.StartCommit)
	}
}
