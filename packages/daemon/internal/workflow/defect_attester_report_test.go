package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Main's choice (a) of 2026-12-16 (INFRA-3570): report_defect is taken from the attester of a task
// that implements nothing, at its own attesting step, before that task's last step passed, and the
// defect names that task (defects.reported_task), read from the reporting claim's open run. This is
// how such an attester, which item 7's prompt tells to report a defect where every input it would
// name is already done, reaches the gained-need rule. Two tasks whose steps share the tester role
// are told apart by their claims' runs. Every other report before the last step stays refused
// DEFECT_BEFORE_LAST_STEP: an implementer reporting in implementing, and a tester of a task that
// implements. A report from a claim with no open run on the issue names no task.

// integrationAttesters is LEGION-208 at testing on a plan of task a, done, and tasks f and g, each
// one tester step of its own agent that needs a and implements nothing, each running at that step on
// an open run of its tester's claim: the claim of each task.
func integrationAttesters(t *testing.T, pool *pgxpool.Pool) (record.Issue, map[string]claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "f", steps: []string{"tester:f"}, agents: []claim.Agent{"f"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "g", steps: []string{"tester:g"}, agents: []claim.Agent{"g"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	claims := map[string]claim.Token{}
	for _, id := range []string{"f", "g"} {
		claims[id] = agentClaim(t, root.Key, claim.Agent(id))
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: id, Kind: record.PlaceStep, Place: 1}, claims[id],
			record.RunEntry{Entry: 1, Task: "Test " + id + "."}, stepClock, true)
	}
	return root, claims
}

// reportedTasks is the reported task of each open defect of key, in order ("" for none).
func reportedTasks(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var tasks []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		open, err := record.NewStore().OpenDefects(t.Context(), tx, key)
		for _, defect := range open {
			tasks = append(tasks, defect.ReportedTask)
		}
		return err
	})
	return tasks
}

func TestAnIntegrationTasksAttesterReportsADefectOfItsOwnTask(t *testing.T) {
	t.Parallel()
	for _, reporter := range []string{"f", "g"} {
		t.Run(reporter+"'s tester", func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root, claims := integrationAttesters(t, pool)
			result := applyFacts(t, pool, engine)("report-"+reporter, intake.DefectReport{Issue: root.Key, Role: claim.RoleTester,
				By: claims[reporter], Text: "Every input this step would fail is already merged.", Head: headOne})
			if result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectRecorded {
				t.Fatalf("the report of %s's tester = %+v (refusal %+v), want it recorded", reporter, result, result.Refusal)
			}
			if got := reportedTasks(t, pool, root.Key); len(got) != 1 || got[0] != reporter {
				t.Fatalf("the open defects of %s name the tasks %q, want the one defect naming %s", root.Key, got, reporter)
			}
		})
	}
}

func TestAReportBeforeTheLastStepFromAnyOtherStepIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		steps []string
		place int
		role  claim.Role
		agent claim.Agent
	}{
		{name: "an implementer in implementing", at: phase.Implementing, steps: []string{"implementer:bi", "tester:bt"}, place: 1,
			role: claim.RoleImplementer, agent: "bi"},
		{name: "a tester of a task that implements", at: phase.Testing, steps: []string{"implementer:bi", "tester:bt"}, place: 2,
			role: claim.RoleTester, agent: "bt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.at)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "b", steps: tc.steps, agents: []claim.Agent{"bi", "bt"}, state: record.TaskRunning, place: stepPlace(tc.place)})
			token := agentClaim(t, root.Key, tc.agent)
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: tc.place}, token,
				record.RunEntry{Entry: 1, Task: "Work on b."}, stepClock, true)
			result := applyFacts(t, pool, engine)("report-b", intake.DefectReport{Issue: root.Key, Role: tc.role, By: token,
				Text: "The retry never stops.", Head: headOne})
			if result.Refusal == nil || result.Refusal.Code != "DEFECT_BEFORE_LAST_STEP" {
				t.Fatalf("the report of %s = %+v (refusal %+v), want DEFECT_BEFORE_LAST_STEP", tc.name, result, result.Refusal)
			}
			if got := reportedTasks(t, pool, root.Key); len(got) != 0 {
				t.Fatalf("the refused report left the defects naming %q, want none", got)
			}
		})
	}
}

// A report from a claim with no open run on the issue names no task, so it makes no task eligible
// for a gained need: the implementer's report in the root's retro, whose claim runs nothing there.
func TestAReportFromAClaimWithNoOpenRunNamesNoTask(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Retro, "retro")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: "implementer-claim"})
	if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: "implementer-claim",
		Text: "The retry never stops.", Head: headOne}); result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the report in retro = %+v, want it recorded", result)
	}
	if got := reportedTasks(t, rig.pool, waitRoot); len(got) != 1 || got[0] != "" {
		t.Fatalf("the open defects of %s name the tasks %q, want one naming none", waitRoot, got)
	}
}
