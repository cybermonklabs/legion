package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Every run of an issue remains readable, not just the latest run of its place: several starts,
// every stored mark and two generations keep their own claim, role and commit bounds. Another
// issue's run is not among them, and an issue with no run has none to return.
func TestAllRunsReadsEveryAttemptAndGenerationWithItsStoredFacts(t *testing.T) {
	t.Parallel()
	st, records := migratedStore(t), NewStore()
	const issue = "LEGION-1"
	place := StepPlace{Task: "a", Kind: PlaceStep, Place: 1}
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	type kept struct {
		generation uint64
		starts     int64
		claim      claim.Token
		role       claim.Role
		mark       StepRun
		start, end string
	}
	want := []kept{
		{1, 1, "legion-legion-legion-1-implementer", "implementer", RunEnded, "", "end-one"},
		{1, 2, "legion-legion-legion-1-implementer-2", "implementer", RunUncounted, "end-one", "end-two"},
		{1, 3, "legion-legion-legion-1-implementer", "implementer", RunEnded, "end-two", "end-three"},
		{2, 4, "legion-legion-legion-1-reviewer", "reviewer", RunOpen, "end-three", ""},
	}
	inTx(t, st, func(tx pgx.Tx) {
		var generation uint64
		for _, row := range want {
			if row.generation != generation {
				generation = row.generation
				v, tasks, steps := ownersPlan(issue, generation, 1, "legion-legion-legion-1-architect", at)
				steps[0].Role = string(row.role)
				steps[0].Type = BuiltinDeployment.Roles[string(row.role)].Type
				putPlan(t, tx, v, tasks, steps)
			}
			start := runStart(place, row.claim, at.Add(time.Duration(row.starts)*time.Minute))
			record := start.Record
			start.Record = func(ref StepRef) StepRecord {
				kept := record(ref)
				if row.start != "" {
					kept.StartCommit = new(row.start)
				}
				return kept
			}
			run, err := records.StartRun(t.Context(), tx, taskOf(t, tx, issue, generation, "a").ID,
				TaskPlace{Kind: PlaceStep, Position: 1}, start)
			must(t, err)
			if row.mark != RunOpen {
				_, ended, err := records.EndRun(t.Context(), tx, run.Ref, row.end)
				if err != nil || !ended {
					t.Fatalf("end run %d: ended %t, %v", row.starts, ended, err)
				}
			}
			if row.mark == RunUncounted {
				// Only a migration writes this mark; keep such a historical row beside counted runs.
				_, err := tx.Exec(t.Context(), `update step_starts set run = 'uncounted' where `+runKey, run.Ref.keyArgs()...)
				must(t, err)
			}
		}
		start(t, tx, "LEGION-2", place, "legion-legion-legion-2-implementer", at)
	})
	inTx(t, st, func(tx pgx.Tx) {
		runs, err := records.AllRuns(t.Context(), tx, issue)
		must(t, err)
		var got []kept
		for _, run := range runs {
			if run.Ref.Issue() != issue || run.Ref.Place() != place {
				t.Fatalf("AllRuns returned another issue or place: %+v", run.Ref)
			}
			got = append(got, kept{run.Ref.Generation(), run.Ref.Starts(), run.Claim, run.Role, run.Mark, run.StartCommit, run.EndCommit})
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("AllRuns = %+v; want every stored run in start order: %+v", got, want)
		}
		if none, err := records.AllRuns(t.Context(), tx, "LEGION-999"); err != nil || len(none) != 0 {
			t.Fatalf("AllRuns of an issue without runs = %+v, %v; want no runs", none, err)
		}
	})
}
