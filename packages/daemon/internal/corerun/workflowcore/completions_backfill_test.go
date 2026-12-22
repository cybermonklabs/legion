package workflowcore_test

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// backfill runs the statements of migrations.PhaseCompletedAtBackfill on r's database, as the
// migration runs them.
func backfill(t *testing.T, r *rig) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == migrations.PhaseCompletedAtBackfill })
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", migrations.PhaseCompletedAtBackfill)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, all[at].SQL)
		return err
	})
}

// A row that holds a completion at the zero time, as migration 0026 left the rows it found and a
// daemon older than it wrote, loads with Completed 0, which the check of
// TestEveryLoadedRowWithACompletionIsCompleted reports. The backfill gives the implementer's row at
// its step its issue's moved_at rounded up to the millisecond, since no entry was raised on the row
// and its task's real completions come later, and the tester's row 1970-01-01T00:00:00.001Z; each
// then loads completed, so the check reports nothing.
func TestTheBackfillCompletesEachRowThatHoldsACompletion(t *testing.T) {
	t.Parallel()
	r, _ := planned(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer,
			Claim: "legion-legion-legion-208-implementer", StepTask: "default", StepPlace: 2, HandoffCommit: "c1"}); err != nil {
			return err
		}
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester,
			Claim: "legion-legion-legion-208-tester", StepTask: "default", StepPlace: 3, HandoffCommit: "c0"})
	})
	rowOf := func(role claim.Role, place int64) func(workflow.Row) bool {
		return func(row workflow.Row) bool {
			return row.Role == string(role) && row.Task == "default" && row.Place == place
		}
	}
	implementer, tester := rowOf(claim.RoleImplementer, 2), rowOf(claim.RoleTester, 3)
	_, uncompleted := completionsOf(r.load(workflow.Event{}).Rows)
	if !slices.ContainsFunc(uncompleted, implementer) || !slices.ContainsFunc(uncompleted, tester) {
		t.Fatalf("the rows holding a completion with Completed not above 0 are %+v, want the implementer's and the tester's at the zero time among them", uncompleted)
	}

	backfill(t, r)

	var movedAt, implemented, tested time.Time
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select moved_at from issues where key = $1`, issueKey).Scan(&movedAt); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select completed_at from phases where issue = $1 and role = 'implementer' and step_task = 'default'
			and step_place = 2`, issueKey).Scan(&implemented); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select completed_at from phases where issue = $1 and role = 'tester' and step_task = 'default'
			and step_place = 3`, issueKey).Scan(&tested)
	})
	if want := roundedUp(movedAt); !implemented.Equal(want) {
		t.Errorf("the implementer's row is completed at %s after the backfill, want its issue's moved_at rounded up to the millisecond, %s", implemented, want)
	}
	if want := time.Date(1970, 1, 1, 0, 0, 0, int(time.Millisecond), time.UTC); !tested.Equal(want) {
		t.Errorf("the tester's row is completed at %s after the backfill, want %s", tested, want)
	}
	loaded := r.load(workflow.Event{}).Rows
	held, uncompleted := completionsOf(loaded)
	if !slices.ContainsFunc(held, implementer) || !slices.ContainsFunc(held, tester) {
		t.Fatalf("the loaded rows holding a completion are %+v, want the implementer's and the tester's among them", held)
	}
	if len(uncompleted) != 0 {
		t.Fatalf("loaded rows holding a completion with Completed not above 0 after the backfill: %+v", uncompleted)
	}
}

// The core writes a row back only where the step changed it (saveRows, save.go:111), with the
// completion time its loader read (clockOf(TimeOf), save.go:146), which keeps a whole millisecond. A
// row the backfill set and the core then wrote again, for a change of another field, still holds the
// time the backfill gave, so its way back finds it and puts the zero time back: for the
// implementer's row at its step, whose time is its raise rounded up to the millisecond, and for the
// tester's, 1970-01-01T00:00:00.001Z.
func TestTheBackfillsWayBackFindsARowTheCoreWroteAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	raised := epoch.Add(-time.Hour + 123*time.Millisecond + 456*time.Microsecond)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleImplementer,
			Claim: "legion-legion-legion-208-implementer", StepPlace: 2, HandoffCommit: "c2", Summary: "implemented"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update phases set entry_raised_at = $2 where issue = $1 and role = 'implementer'`, issueKey, raised); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleTester,
			Claim: "legion-legion-legion-208-tester", StepPlace: 3, HandoffCommit: "c3", Summary: "tested"})
	})
	backfill(t, r)
	completions := func() map[string]time.Time {
		t.Helper()
		read := map[string]time.Time{}
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			rows, err := record.NewStore().Phases(ctx, tx, issueKey)
			for _, row := range rows {
				read[string(row.Role)+"/"+row.Summary] = row.CompletedAt
			}
			return err
		})
		return read
	}
	want := map[string]time.Time{
		"implementer/implemented": roundedUp(raised),
		"tester/tested":           time.Date(1970, 1, 1, 0, 0, 0, int(time.Millisecond), time.UTC),
	}
	if got := completions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the backfill the rows are completed at %v, want %v", got, want)
	}
	r.carry("written-again", func(s *workflow.State) {
		for i := range s.Rows {
			s.Rows[i].Summary += ", written again"
		}
	})
	again := map[string]time.Time{
		"implementer/implemented, written again": want["implementer/implemented"],
		"tester/tested, written again":           want["tester/tested"],
	}
	if got := completions(); !reflect.DeepEqual(got, again) {
		t.Fatalf("after the core wrote the rows again they are completed at %v, want %v: the time the backfill gave", got, again)
	}
	block, err := migrations.WayBack(migrations.PhaseCompletedAtBackfill)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), block); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	back := map[string]time.Time{"implementer/implemented, written again": {}, "tester/tested, written again": {}}
	if got := completions(); !reflect.DeepEqual(got, back) {
		t.Fatalf("after the way back the rows are completed at %v, want %v: each row the core wrote again found and put back at the zero time", got, back)
	}
}

// roundedUp is t rounded up to the whole millisecond, as the backfill rounds a raise (the store
// keeps a microsecond).
func roundedUp(t time.Time) time.Time {
	return t.Add(999 * time.Microsecond).Truncate(time.Millisecond)
}

// The report a move carries where no carrier enters the step is the completed row of the task whose
// completion is the latest (workflowcore's lastReport, which orders rows by completed_at), and the
// backfill changes which row that is for no task that holds a real completion: a completion with no
// time sorts before every real completion of its task, as the zero time did. Here the tester's completion is real, a minute before
// epoch, and the implementer's, written before 0026, has no time; its entry was raised an hour after
// the tester's completion. After the backfill the implementer's row is completed a millisecond before
// the tester's, and the move into accepting on a person's approval carries the tester's row
// (tester_passed). The control: the implementer's entry raised an hour before the tester's completion
// keeps that raise as its time, and the move carries the tester's row too.
func TestTheBackfillKeepsTheReportAMoveCarries(t *testing.T) {
	t.Parallel()
	testerCompleted := epoch.Add(-time.Minute)
	for _, tc := range []struct {
		name      string
		raised    time.Time
		completed time.Time
	}{
		{"the implementer's entry raised after the tester's real completion", epoch.Add(time.Hour), testerCompleted.Add(-time.Millisecond)},
		{"control: raised before it", epoch.Add(-time.Hour), epoch.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			var logged bytes.Buffer
			r.log = slog.New(slog.NewTextHandler(&logged, nil))
			r.completed(record.PhaseRow{Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester", StepPlace: 3, HandoffCommit: "c3",
				Verdict: workflow.VerdictPass, Summary: "the tests pass", HandoffRecord: "rec-test", HandoffVersion: 1, HandoffSession: "ses-tester"})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleImplementer,
					Claim: "legion-legion-legion-208-implementer", StepPlace: 2, HandoffCommit: "c2", Summary: "implemented",
					HandoffRecord: "rec-impl", HandoffVersion: 1, HandoffSession: "ses-implementer"}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update phases set entry_raised_at = $2 where issue = $1 and role = 'implementer'
					and step_task = 'default' and step_place = 2`, issueKey, tc.raised); err != nil {
					return err
				}
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", Role: claim.RoleReviewer,
					Claim: "legion-legion-legion-208-reviewer", StepPlace: 4,
					Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: "c3", Person: true}})
			})
			backfill(t, r)
			var completed time.Time
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select completed_at from phases where issue = $1 and role = 'implementer' and step_task = 'default'
					and step_place = 2`, issueKey).Scan(&completed)
			})
			if !completed.Equal(tc.completed) {
				t.Errorf("the implementer's row is completed at %s after the backfill, want %s", completed, tc.completed)
			}
			moved := movesIntoAccepting(t, r, &logged)
			if len(moved) != 1 || !strings.Contains(moved[0], " trigger=tester_passed ") {
				t.Fatalf("the moves into accepting logged %q, want one naming trigger=tester_passed: the tester's real completion is the latest", moved)
			}
		})
	}
}
