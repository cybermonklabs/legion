package record

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Every run holds a claim: the copy's premise that a run names the claim that runs it. The store's
// two run writers, StartRun and OpenUncountedStep, refuse a start that names no claim before any
// SQL (startRefusal), and write nothing; and the table refuses a run row whose claim is empty
// (step_starts_claim_check, store migration 20261207052831), which the same row with a claim does
// not trip, so the refusal is the claim's. A start that names a claim writes its run with it.
func TestPremiseEveryRunHoldsAClaim(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	const tester claim.Token = "legion-legion-legion-1-tester"
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	testing3 := StepPlace{Task: "default", Kind: PlaceStep, Place: 3}
	place := TaskPlace{Kind: PlaceStep, Position: 3}
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		task := runTask(t, tx, "LEGION-1", 2, "default")
		if _, err := records.StartRun(ctx, tx, task, place, runStart(testing3, "", at)); err == nil || !strings.Contains(err.Error(), "names no claim") {
			t.Fatalf("StartRun naming no claim answered %v, want its refusal of a start that names no claim", err)
		}
		if _, err := records.OpenUncountedStep(ctx, tx, task, place, runStart(testing3, "", at)); err == nil || !strings.Contains(err.Error(), "names no claim") {
			t.Fatalf("OpenUncountedStep naming no claim answered %v, want its refusal of a start that names no claim", err)
		}
		if runs := runsOf(t, tx, "LEGION-1"); len(runs) != 0 {
			t.Fatalf("the refused starts left the runs %q, want none", runs)
		}
		insert := func(starts int, token string) error {
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = sp.Rollback(context.Background()) }()
			if _, err := sp.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
				values ('LEGION-1', 2, 'default', 'step', 3, $1, $2, $3, 'ended', '{}'::jsonb, 0, 'legion/LEGION-1', 'tester')`, starts, token, at); err != nil {
				return err
			}
			return sp.Commit(ctx)
		}
		if err := insert(7, ""); err == nil || !strings.Contains(err.Error(), "step_starts_claim_check") || !strings.Contains(err.Error(), "23514") {
			t.Fatalf("a run row with no claim was answered %v, want step_starts_claim_check to refuse it (SQLSTATE 23514)", err)
		}
		if err := insert(8, string(tester)); err != nil {
			t.Fatalf("the same run row with the claim %s was refused: %v; the refusal above proves nothing", tester, err)
		}
		run, err := records.StartRun(ctx, tx, task, place, runStart(testing3, tester, at))
		if err != nil || run.Claim != tester {
			t.Fatalf("StartRun naming %s answered %+v, %v; want its run holding that claim", tester, run, err)
		}
	})
}
