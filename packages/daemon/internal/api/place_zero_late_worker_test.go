package api

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A late report the route leaves to the workflow core. Where the task gives the role no place, the
// core's worker check reads the claim of the role's newest run, of any task, since that claim is the
// one that works the role now; where the task gives the role a place, it reads the claim of that
// place. The row a report the core takes completes is its own task's either way, so a late report
// never completes another task's row. Each case runs the route on a seeded state with the helpers of
// place_zero_late_report_test.go.

// TestALatePassIgnoresAnEntryReplacedByAnEntryZeroRun: t's removed tester step as in
// TestANumberedAgentsLateReportOfARemovedStep, m's tester run under own open at entry 2, and
// tester-2's claim serving entry 0, so the route's entry comparison reads no difference. In
// "replaced", own's entry-2 run of m's step 2 ended and own started m's step 2 again with no entry,
// open: the core's run loader reads that entry-0 run in its place, so the tester's newest run it
// loads is tester-2's own run of t, and the report is taken on t's own row. The control keeps m's
// entry-2 run current: the worker check reads it, under own, and refuses the report 409
// HANDOFF_NOT_THE_STEPS_WORKER, its key unspent. Either way the route writes the handoff record
// first.
func TestALatePassIgnoresAnEntryReplacedByAnEntryZeroRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		replaced bool
	}{
		{name: "m's entry-2 run replaced by an entry-0 run", replaced: true},
		{name: "control: m's entry-2 run stays current", replaced: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-238"
			second, own, c := seedRemovedTesterStep(t, h, key, "tester", true, record.TaskRunning, 0)
			if tc.replaced {
				commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					runs, err := records.OpenRuns(ctx, tx, []string{key})
					if err != nil {
						return err
					}
					ended := 0
					for _, run := range runs {
						if run.Claim == own {
							if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
								return err
							}
							ended++
						}
					}
					if ended != 1 {
						t.Errorf("ended %d open runs of own, want m's one", ended)
					}
					// A start with no entry, as admit's StartStepRecord writes for a task's standing
					// place with no open run (workflow/steps.go).
					return startStepRun(ctx, t, tx, key, "m", 2, own, 0, time.Now().UTC().Truncate(time.Microsecond), true)
				})
			}
			before := handoffRecordsWritten(t, h)

			resp := h.complete(latePassOfT(t, c))

			want := lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}
			if !tc.replaced {
				want = lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_THE_STEPS_WORKER",
					words: workerRefusalWords(second, own, claim.RoleTester, key), written: 1}
			}
			holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, want)
		})
	}
}

// TestALateReportBesideTheRolesNewerRunOfTheSameTask: t's line held two tester steps under two
// claims, step 2 (agent tester-2) and step 3 (agent tester, the role's own claim). tester-2's run of
// step 2 ended at entry 1; where newer, the tester's run of step 3 started later at entry 2 and
// ended. A plan version took both tester steps off t's line, which keeps step 1 alone, so t gives the
// tester no place; t stands at its implementer step 1. tester-2, still in its turn and serving entry
// 0, sends t's late pass, which the route's entry comparison leaves to the core. The tester's newest
// run is t's own step-3 run, under another claim: the core's worker check reads it, whatever its
// task, and refuses the report 409 HANDOFF_NOT_THE_STEPS_WORKER, its key unspent. The control: no
// newer run, and the report is taken on t's own row. Either way the route writes the handoff record
// first.
func TestALateReportBesideTheRolesNewerRunOfTheSameTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		newer bool
	}{
		{name: "the tester's newer run of t under its own claim, serving entry 0", newer: true},
		{name: "control: no newer run, serving entry 0", newer: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-239"
			second, own := agentClaim(t, key, "tester-2"), roleClaim(t, key, claim.RoleTester)
			seedPlan(t, h, key, []record.PlanTask{
				{Task: "t", BlockText: "Task t.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			}, []record.PlanStep{
				{Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
				{Task: "t", Position: 3, Role: "tester", Type: "testing", Agent: "tester"},
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				if err := endSeededRuns(ctx, tx, key); err != nil {
					return err
				}
				if err := startWorkerRun(ctx, t, tx, key, claim.RoleTester, "t", 2, second, 1, at, false); err != nil {
					return err
				}
				if tc.newer {
					if err := startWorkerRun(ctx, t, tx, key, claim.RoleTester, "t", 3, own, 2, at.Add(time.Hour), false); err != nil {
						return err
					}
				}
				// The plan version: both tester steps leave t's line (it keeps step 1 alone, no gap), and
				// t stands at its implementer step 1.
				if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position in (2, 3)`, key); err != nil {
					return err
				}
				records := record.NewStore()
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			})
			c := claimInTurn(t, h, key, claim.RoleTester, second, phase.Testing, 0)
			before := handoffRecordsWritten(t, h)

			resp := h.complete(latePassOfT(t, c))

			want := lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}
			if tc.newer {
				want = lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_THE_STEPS_WORKER",
					words: workerRefusalWords(second, own, claim.RoleTester, key), written: 1}
			}
			holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, want)
		})
	}
}

// TestALateReportOfAStepItsRoleKeepsAnotherPlaceForAnswersAsTheCore: t's tester step (agent
// tester-2) at place 2 ran at entry 1 and ended; a plan version swapped t's places 2 and 3, so place
// 2 is now the reviewer's and the tester keeps a step on t at place 3 (agent tester-2). t stands at
// its implementer step 1. Where m runs, the tester's own claim runs m's tester step, open, at entry 2.
// tester-2, still in its turn of t's test (served entry 1), sends t's late pass. The route's entry
// comparison reads the tester's entry at place 3, where no run raised one, so it leaves the report to
// the core. The core reads the tester at its place on t (place 3), whose worker is tester-2, never
// the role's newest run, and its left-phase rule refuses the report 409 HANDOFF_NOT_CURRENT_PHASE,
// spending its key, whatever m runs. The route writes the handoff record first.
func TestALateReportOfAStepItsRoleKeepsAnotherPlaceForAnswersAsTheCore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mTester bool
	}{
		{name: "m runs the tester's newest run under its own claim", mTester: true},
		{name: "control: m runs no tester", mTester: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-236"
			second, own := agentClaim(t, key, "tester-2"), roleClaim(t, key, claim.RoleTester)
			seedPlan(t, h, key, []record.PlanTask{
				{Task: "t", BlockText: "Task t.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				{Task: "m", BlockText: "Task m.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				{Task: "z", BlockText: "Task z.", Needs: []string{"t", "m"}, State: record.TaskWaiting},
			}, []record.PlanStep{
				{Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
				{Task: "t", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"},
				{Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
				{Task: "z", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				if err := endSeededRuns(ctx, tx, key); err != nil {
					return err
				}
				if err := startWorkerRun(ctx, t, tx, key, claim.RoleTester, "t", 2, second, 1, at, false); err != nil {
					return err
				}
				if tc.mTester {
					if err := startTesterRunOfM(ctx, t, tx, key, own, at.Add(time.Hour)); err != nil {
						return err
					}
				}
				// The plan version: t's places 2 and 3 swap roles; the tester keeps a step on t, at place 3.
				if _, err := tx.Exec(ctx, `update plan_steps set
						role = case position when 2 then 'reviewer' else 'tester' end,
						type = case position when 2 then 'review' else 'testing' end,
						agent = case position when 2 then 'reviewer' else 'tester-2' end
					where issue = $1 and generation = 1 and task = 't' and position in (2, 3)`, key); err != nil {
					return err
				}
				records := record.NewStore()
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			})
			c := claimInTurn(t, h, key, claim.RoleTester, second, phase.Testing, 1)
			before := handoffRecordsWritten(t, h)

			resp := h.complete(latePassOfT(t, c))

			holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE",
				words: notRunningImplementing(key), keys: 1, written: 1})
		})
	}
}
