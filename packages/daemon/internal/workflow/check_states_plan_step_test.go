package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkerRowOf is the verdict and the check states serial that the checker's row of key's step 2
// of task a holds.
func checkerRowOf(t *testing.T, pool *pgxpool.Pool, key string) (string, *int64) {
	t.Helper()
	var verdict string
	var serial *int64
	if err := pool.QueryRow(t.Context(), `select verdict, states_serial from phases
		where issue = $1 and role = 'checker' and step_task = 'a' and step_place = 2`, key).Scan(&verdict, &serial); err != nil {
		t.Fatalf("read the checker's row of %s: %v", key, err)
	}
	return verdict, serial
}

// A step of the type testing of a role the plan defines is decided as the tester's step is: the
// checker of plan `implementer checker reviewer`, at step 2, completes at its head with the
// verdict pass. On a test record that carries a serial, its row holds no verdict, and the check
// states at that head decide the step. A check that reads no ends the step failed, returning the
// work to the implementer's step 1. Checks that read yes end it passed and move the task on to the
// reviewer. States held at the pass decide at once. Where none is held, the pass moves nothing,
// and the state events decide the step once they arrive. On a record with no serial, the
// checker's verdict decides whatever the states read, as before. Either way the end of the step's
// run names the checker's test record as its report, by which the timeline names the record's role.
func TestAPlanTestingStepMovesOnItsCheckStates(t *testing.T) {
	t.Parallel()
	failing := []intake.DispatchCheckState{passOf("k1", "checker"), stateOf("k2", "no", "fail")}
	passing := []intake.DispatchCheckState{passOf("k1", "checker"), passOf("k2", "checker")}
	implementing := 1
	for _, tc := range []struct {
		name string
		// before is the states the issue holds at the completion, and after the states that arrive
		// once the completion is taken.
		before, after []intake.DispatchCheckState
		serial        bool
		verdict       string
		want          phase.Phase
		result        string
		back          *int
	}{
		{name: "a serial record, a check reads no before the pass", before: failing, serial: true, verdict: "pass",
			want: phase.Implementing, result: string(ResultFailed), back: &implementing},
		{name: "a serial record, each check reads yes before the pass", before: passing, serial: true, verdict: "pass",
			want: phase.Reviewing, result: string(ResultPassed)},
		{name: "a serial record, a check reads no after the pass", after: failing, serial: true, verdict: "pass",
			want: phase.Implementing, result: string(ResultFailed), back: &implementing},
		{name: "a serial record, each check reads yes after the pass", after: passing, serial: true, verdict: "pass",
			want: phase.Reviewing, result: string(ResultPassed)},
		{name: "control: no serial, the verdict pass beside a check that reads no", before: failing, verdict: "pass",
			want: phase.Reviewing, result: string(ResultPassed)},
		{name: "control: no serial, the verdict fail beside checks that read yes", before: passing, verdict: "fail",
			want: phase.Implementing, result: string(ResultFailed), back: &implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			if tc.before != nil {
				applyStates(t, pool, engine, root.Key, statesRepo, headOne, 1, tc.before...)
			}
			fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: wakeTokenOf(t, root.Key, "checker"),
				Summary: "checked", Verdict: tc.verdict, Commit: headOne, HandoffRecord: "test-1", HandoffVersion: 1}
			if tc.serial {
				fact.StatesSerial = new(int64(len(tc.before) + len(tc.after)))
			}
			applyFactOf(t, pool, engine, "api", "checked", fact)
			verdict, serial := checkerRowOf(t, pool, root.Key)
			if tc.serial && (verdict != "" || serial == nil) || !tc.serial && (verdict != tc.verdict || serial != nil) {
				t.Fatalf("the checker's row after its %s = verdict %q, serial %v; want no verdict and a serial on a serial record, else the verdict and no serial",
					tc.verdict, verdict, serial)
			}
			if tc.after != nil {
				assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
				applyStates(t, pool, engine, root.Key, statesRepo, headOne, 1, tc.after...)
			}
			assertPhase(t, pool, tc.want)
			_, end := runOf(stepWrites(t, pool, root.Key), record.PlaceStep, 2)
			assertEndOf(t, end, "a", record.PlaceStep, 2, 1, tc.result, tc.back)
			if end.Report == nil || *end.Report != "test-1" {
				t.Fatalf("the end of the checker's step 2 names the report %v, want its test record test-1", end.Report)
			}
		})
	}
}
