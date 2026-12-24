package record

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTheRecordNamesTheAgentOfARunThatIsNotEnded(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const tester, architect = "legion-legion-legion-1-tester", "legion-legion-legion-2-architect"
	testing3, accepting5 := StepPlace{Task: "default", Kind: "step", Place: 3}, StepPlace{Task: "default", Kind: "step", Place: 5}
	at := time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		on := func(agent, issue string, want bool) {
			t.Helper()
			if got, err := RunsAStepOn(t.Context(), tx, agent, issue); err != nil || got != want {
				t.Fatalf("RunsAStepOn(%s, %s) = %v, %v; want %v", agent, issue, got, err, want)
			}
		}
		anywhere := func(agent string, want bool) {
			t.Helper()
			if got, err := RunsAStep(t.Context(), tx, agent); err != nil || got != want {
				t.Fatalf("RunsAStep(%s) = %v, %v; want %v", agent, got, err, want)
			}
		}
		on(tester, "LEGION-1", false)
		anywhere(tester, false)

		run := start(t, tx, "LEGION-1", testing3, tester, at)
		start(t, tx, "LEGION-3", accepting5, architect, at)
		on(tester, "LEGION-1", true)
		anywhere(tester, true)
		on(tester, "LEGION-3", false)
		on(architect, "LEGION-1", false)
		on(architect, "LEGION-3", true)
		anywhere(architect, true)

		end(t, tx, run.Ref)
		on(tester, "LEGION-1", false)
		anywhere(tester, false)

		if _, err := tx.Exec(t.Context(), `update step_starts set run = 'uncounted' where issue = 'LEGION-1'`); err != nil {
			t.Fatalf("mark the place uncounted as the roll forward does: %v", err)
		}
		on(tester, "LEGION-1", true)
		anywhere(tester, true)
	})
}

func TestRunsAStepIsServedByAnIndexOfTheRunsNotEnded(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
			t.Fatalf("price out sequential scans: %v", err)
		}
		rows, err := tx.Query(t.Context(), `explain select exists(select 1 from step_starts where claim = $1 and run <> $2)`,
			"legion-legion-legion-1-tester", RunEnded)
		if err != nil {
			t.Fatalf("explain RunsAStep's read: %v", err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		if text := strings.Join(plan, "\n"); !strings.Contains(text, "step_starts_running_claim") {
			t.Fatalf("RunsAStep's read is planned as\n%s\nwant it served by the index step_starts_running_claim", text)
		}
	})
}
