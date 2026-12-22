package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532 t-g1-p0, review round 2 of #11518: a late report the route's late-run fence leaves to
// the workflow core gets main's answer (b1ddce75). The core's worker check reads the claim of the
// role's newest run among the runs it loads, of any task, where the task gives the role no place
// (#11248's roleEntryRun), and the claim of the role's place where the task gives it one; the row a
// report it takes completes is its own task's either way. Each case runs the route on a seeded
// state with the helpers of place_zero_late_report_test.go.

// lwAnswer is main's answer to a late report of task t through the route, and what the record holds
// after it: the status, the refusal's code and distinctive words ("" for a 200), whether t's own
// (t, 0, role) row is completed, the count of completion keys the intake spent, and the count of
// handoff records the route wrote to Dispatch.
type lwAnswer struct {
	status  int
	code    string
	words   string
	taken   bool
	keys    int
	written int
}

// lwHolds fails t where resp, the answer to role's late report of task t of key, or what the record
// holds after it, differs from want; before is the count of handoff records written before it.
func lwHolds(t *testing.T, h *harness, key string, role claim.Role, resp *httptest.ResponseRecorder, before int, want lwAnswer) {
	t.Helper()
	body := resp.Body.String()
	row, held := lrRow(t, h, key, role, "t", 0)
	keys := completionKeys(t, h, key)
	written := lrWritten(t, h) - before
	if resp.Code != want.status {
		t.Fatalf("the late report answered %d, want main's %d; body %s; t's own (t, 0, %s) row %+v (held %t); completion keys %q; handoff records written %d",
			resp.Code, want.status, body, role, row, held, keys, written)
	}
	if want.code != "" && !strings.Contains(body, `"code":"`+want.code+`"`) {
		t.Errorf("the refusal = %s, want main's code %s", body, want.code)
	}
	if want.words != "" && !strings.Contains(body, want.words) {
		t.Errorf("the refusal = %s, want main's words %q", body, want.words)
	}
	if taken := held && row.Completed(); taken != want.taken {
		t.Errorf("t's own (t, 0, %s) row = %+v (held %t), completed %t; want completed %t", role, row, held, taken, want.taken)
	}
	if len(keys) != want.keys {
		t.Errorf("completion keys = %q, want %d: main's core spends the key of what it takes and of a left-phase refusal, not of a worker refusal", keys, want.keys)
	}
	if written != want.written {
		t.Errorf("the late report wrote %d handoff records to Dispatch, want main's %d: the route writes it before the core judges", written, want.written)
	}
}

// lwWorkerWords is #11248's worker refusal of second's completion as role of key, where worker works
// the step.
func lwWorkerWords(second, worker claim.Token, role claim.Role, key string) string {
	return string(second) + " is a claim of the " + string(role) + " of " + key + ", and " + string(worker) +
		" works its step: only that claim's completion reports the step; this completion changed nothing"
}

// TestALatePassIgnoresAnEntryReplacedByAnEntryZeroRun (review finding Q2-5): t's removed tester step
// as in TestANumberedAgentsLateReportOfARemovedStep, m's tester run under own open at entry 2, and
// tester-2's claim serving entry 0, so the route's entry comparison reads no difference. In
// "replaced", own's entry-2 run of m's step 2 ended and own started m's step 2 again with no entry,
// open: the core's run loader reads that entry-0 run in its place (workflowcore's runs), so the
// tester's newest run it loads is tester-2's own run of t, and the report is taken on t's own row.
// The control keeps m's entry-2 run current: the worker check reads it, under own, and refuses the
// report 409 HANDOFF_NOT_THE_STEPS_WORKER, its key unspent. Either way the route writes the handoff
// record first.
func TestALatePassIgnoresAnEntryReplacedByAnEntryZeroRun(t *testing.T) {
	for _, tc := range []struct {
		name     string
		replaced bool
		worker   bool
	}{
		{name: "m's entry-2 run replaced by an entry-0 run", replaced: true},
		{name: "control: m's entry-2 run stays current", replaced: false, worker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-238"
			second, own, c := lrRemovedTester(t, h, key, true, record.TaskRunning, 0)
			if tc.replaced {
				lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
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
					// A start with no entry (record.RunEntry{}), as admit's StartStepRecord writes for a
					// task's standing place with no open run (workflow/steps.go).
					at := time.Now().UTC().Truncate(time.Microsecond)
					place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
					_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "m"), place, record.RunStart{Claim: own, StartedAt: at,
						Record: func(record.StepRef) record.StepRecord {
							return record.StepRecord{Task: "m", Step: place.Position, Kind: place.Kind, Agent: string(own), Generation: 1, StartedAt: &at}
						}})
					return err
				})
			}
			before := lrWritten(t, h)

			resp := h.complete(lrLatePass(t, c))

			want := lwAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}
			if tc.worker {
				want = lwAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_THE_STEPS_WORKER",
					words: lwWorkerWords(second, own, claim.RoleTester, key), written: 1}
			}
			lwHolds(t, h, key, claim.RoleTester, resp, before, want)
		})
	}
}

// TestALateReportBesideTheRolesNewerRunOfTheSameTask (review finding F-1): t's line held two tester
// steps under two claims, step 2 (agent tester-2) and step 3 (agent tester, the role's own claim).
// tester-2's run of step 2 ended at entry 1; where newer, the tester's run of step 3 started later at
// entry 2 and ended. A plan version took both tester steps off t's line, which keeps step 1 alone, so
// t gives the tester no place; t stands at its implementer step 1. tester-2, still in its turn and
// serving entry 0, sends t's late pass, which the route's entry comparison leaves to the core. The
// tester's newest run is t's own step-3 run, under another claim: the core's worker check reads it,
// whatever its task, and refuses the report 409 HANDOFF_NOT_THE_STEPS_WORKER, its key unspent. The
// control: no newer run, and the report is taken on t's own row. Either way the route writes the
// handoff record first.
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
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			second, err := claim.AgentToken(project, key, "tester-2")
			if err != nil {
				t.Fatal(err)
			}
			own, err := claim.NewToken(testProject, key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
				GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{
					{Issue: key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				}, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
					{Issue: key, Generation: 1, Task: "t", Position: 3, Role: "tester", Type: "testing", Agent: "tester"},
				})
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				openRuns, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range openRuns {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := lrStart(ctx, t, tx, key, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, second, 1, at, false); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: second}); err != nil {
					return err
				}
				if tc.newer {
					if err := lrStart(ctx, t, tx, key, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 3}, own, 2, at.Add(time.Hour), false); err != nil {
						return err
					}
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "t", StepPlace: 3, Claim: own}); err != nil {
						return err
					}
				}
				// The plan version: both tester steps leave t's line (it keeps step 1 alone, no gap), and
				// t stands at its implementer step 1.
				if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position in (2, 3)`, key); err != nil {
					return err
				}
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			})
			c := lrClaim(t, h, key, claim.RoleTester, second, phase.Testing, 0)
			before := lrWritten(t, h)

			resp := h.complete(lrLatePass(t, c))

			want := lwAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}
			if tc.newer {
				want = lwAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_THE_STEPS_WORKER",
					words: lwWorkerWords(second, own, claim.RoleTester, key), written: 1}
			}
			lwHolds(t, h, key, claim.RoleTester, resp, before, want)
		})
	}
}

// TestALateReportOfAStepItsRoleKeepsAnotherPlaceForAnswersAsTheCore (review finding D-1): t's tester
// step (agent tester-2) at place 2 ran at entry 1 and ended; a plan version swapped t's places 2 and
// 3, so place 2 is now the reviewer's and the tester keeps a step on t at place 3 (agent tester-2). t
// stands at its implementer step 1. Where m runs, the tester's own claim runs m's tester step, open,
// at entry 2. tester-2, still in its turn of t's test (served entry 1), sends t's late pass. The
// route's entry comparison reads the tester's entry at place 3, where no run raised one, so it leaves
// the report to the core. The core reads the tester at its place on t (place 3), whose worker is
// tester-2, never the role's newest run, and its left-phase rule refuses the report 409
// HANDOFF_NOT_CURRENT_PHASE, spending its key, whatever m runs. The route writes the handoff record
// first.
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
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			second, err := claim.AgentToken(project, key, "tester-2")
			if err != nil {
				t.Fatal(err)
			}
			own, err := claim.NewToken(testProject, key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
				GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{
					{Issue: key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					// z needs t and m: the plan's one task no task needs, which merges (main's PLAN_SINKS_HELD rule).
					{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", Needs: []string{"t", "m"}, State: record.TaskWaiting},
				}, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
					{Issue: key, Generation: 1, Task: "t", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"},
					{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
					{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
				})
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				openRuns, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range openRuns {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := lrStart(ctx, t, tx, key, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, second, 1, at, false); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: second}); err != nil {
					return err
				}
				if tc.mTester {
					if err := lrNewerTesterRun(ctx, t, tx, key, own, at.Add(time.Hour)); err != nil {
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
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			})
			c := lrClaim(t, h, key, claim.RoleTester, second, phase.Testing, 1)
			before := lrWritten(t, h)

			resp := h.complete(lrLatePass(t, c))

			lwHolds(t, h, key, claim.RoleTester, resp, before, lwAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE",
				words: "the tester does not run phase implementing of " + key, keys: 1, written: 1})
		})
	}
}
