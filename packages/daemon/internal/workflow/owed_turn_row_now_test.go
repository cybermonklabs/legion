package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A role's row now is the row of the step of the run whose start raised the role's highest entry
// (record.RoleRowNowRun over the issue's entry runs, read by rowNowOf), and a worker weighed on that row
// (PhaseWorkerOwedTurn) is owed a turn by its completion alone: a completion recorded on any other
// row of the role is no completion of the entry the worker serves. The tester works the three
// steps of task a; its run at step 2 raised entry 3, above its runs at step 1 (entry 1) and at
// step 3 (entry 2, the step the task stands at). Where the rows of steps 1 and 3 hold a completion
// and step 2's none, the worker is owed its turn; where step 2's holds one and the other two none,
// it is owed none. So the row read is step 2's in both: neither the row of the step the task
// stands at nor the later step. A role with no row and no run is read the empty row, and is owed
// its turn.
func TestThePhaseWorkerOwedTurnIsReadOffTheRolesRowNow(t *testing.T) {
	t.Parallel()
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		completed map[int]bool
		owed      bool
	}{
		{name: "the row now holds no completion, the rows of the steps around it one each", completed: map[int]bool{1: true, 3: true}, owed: true},
		{name: "the row now holds a completion, the rows of the steps around it none", completed: map[int]bool{2: true}, owed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Testing)
			tester := wakeTokenOf(t, root.Key, claim.RoleTester)
			seedStepRun(t, pool, root.Key, root.Generation, []claim.Role{claim.RoleTester, claim.RoleTester, claim.RoleTester}, 3, tester)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, records := t.Context(), record.NewStore()
				// The open run of step 3 the seed started raised no entry; the start of each step
				// raises the tester's entry as written here, step 2's last but one.
				open, _, err := records.LatestRun(ctx, tx, root.Key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 3})
				if err != nil {
					return err
				}
				if _, _, err := records.EndRun(ctx, tx, open.Ref, ""); err != nil {
					return err
				}
				task := storedTaskID(t, tx, records, root.Key, root.Generation, "a")
				for i, raised := range []struct {
					place int
					entry int64
					open  bool
				}{{place: 1, entry: 1}, {place: 2, entry: 3}, {place: 3, entry: 2, open: true}} {
					at := stepClock.Add(time.Duration(i) * time.Minute)
					place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: raised.place}
					run, err := records.StartRun(ctx, tx, task, stepPlace(raised.place), record.RunStart{Claim: tester, StartedAt: at,
						Entry: record.RunEntry{Entry: raised.entry, Task: "test this change"},
						Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: StepID(root.Key, root.Generation, place, ref.Starts()), Task: "a", Step: raised.place,
								Kind: record.PlaceStep, Agent: string(tester), Generation: root.Generation, StartedAt: &at}
						}})
					if err != nil {
						return err
					}
					if !raised.open {
						if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
							return err
						}
					}
					row := record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: tester, StepTask: "a", StepPlace: raised.place}
					if tc.completed[raised.place] {
						row.CompletedAt = done
					}
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				return nil
			})
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
				row := rowNowOf(t, pool, root.Key, role)
				row.Issue, row.Role = root.Key, role
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), record.NewStore()
					owed, err := PhaseWorkerOwedTurn(ctx, records, ghrepo.Renames{}, tx, root, row.StepTask, plan.RunsAs(string(role)), row)
					if err != nil {
						t.Fatalf("PhaseWorkerOwedTurn(%s): %v", role, err)
					}
					switch {
					case role == claim.RoleTester && owed != tc.owed:
						t.Fatalf("PhaseWorkerOwedTurn(tester) on its row now %+v = owed %t; want %t, as the row of step 2, the step of the run that raised entry 3, reads",
							row, owed, tc.owed)
					case role == claim.RoleReviewer && !owed:
						t.Fatalf("PhaseWorkerOwedTurn(reviewer) on its row now %+v = owed %t; want the empty row of %s's reviewer, owed its turn", row, owed, root.Key)
					}
					return nil
				})
			}
		})
	}
}
