package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestADeploymentRolesLateReportOfARemovedStep: two deployment roles of the type testing, linter and
// checker, both run as phase step. Task t stands at its checker step (step 1). linter-2 worked t's
// linter step 2 (entry 1, ended), and a plan version then took that step off t's line. linter-2,
// still in its turn of t's step, sends a late pass through the completion route: a report of phase
// step, the phase t stands in, so the route's late-run fence leaves it to the workflow core. The core
// reads it on linter-2's own run of t (ownRunOn), and its worker check reads the linter's newest run,
// as main's does (#11248):
//   - Where m runs its own linter step (the role's own claim, entry 2, open), that run is the
//     linter's newest, under another claim, and the core refuses the report 409
//     HANDOFF_NOT_THE_STEPS_WORKER, its key unspent, t's own row untouched.
//   - Where m's linter step runs no run yet, linter-2's own run of t is the linter's newest, the
//     worker check passes it, and rule 9a refuses it, unspent: 409 HANDOFF_NOT_CURRENT_STEP, t at its
//     checker step.
//
// legion-v30.25.4's route answers HANDOFF_STALE_ENTRY. A deployment role's completion carries no
// report, so the route writes no handoff record to Dispatch. The case where t's linter step still
// stands after its checker step is rule 9a's own (report_place_route_test.go).
//
// The controls: t's own checker reports t's step, and m's own linter reports m's step; each is taken
// and moves its task.
//
// The faults it catches: the place-0 report read on the role's newest run of another task, whose
// claim is not linter-2's, and a worker check that reads linter-2's own run where another claim runs
// the linter's newest.
func TestADeploymentRolesLateReportOfARemovedStep(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mRuns    bool
		from     string
		wantCode int
		refusal  string
		moved    string
	}{
		{name: "removed: linter-2's late report, m's linter running the linter's newest run", mRuns: true, from: "linter-2",
			wantCode: http.StatusConflict, refusal: "HANDOFF_NOT_THE_STEPS_WORKER"},
		{name: "removed: linter-2's late report, its own run the linter's newest", mRuns: false, from: "linter-2",
			wantCode: http.StatusConflict, refusal: "HANDOFF_NOT_CURRENT_STEP"},
		{name: "control: t's own checker reports t's step", mRuns: true, from: "checker", wantCode: http.StatusOK, moved: "t"},
		{name: "control: m's own linter reports m's step", mRuns: true, from: "linter", wantCode: http.StatusOK, moved: "m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			roles := plan.BuiltinRoles()
			roles["linter"] = plan.RoleDef{Name: "linter", Type: plan.TypeTesting}
			roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
			h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: roles}})
			ctx := t.Context()
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: "owner", GivenAt: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", Needs: []string{"t", "m"}, State: record.TaskWaiting},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "t", Position: 1, Role: "checker", Type: plan.TypeTesting, Agent: "checker"},
					{Issue: key, Generation: 1, Task: "t", Position: 2, Role: "linter", Type: plan.TypeTesting, Agent: "linter-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "linter", Type: plan.TypeTesting, Agent: "linter"},
					{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "checker", Type: plan.TypeTesting, Agent: "checker"},
				}
				return record.NewStore().PutPlan(ctx, tx, version, tasks, steps)
			}); err != nil {
				t.Fatalf("seed the plan of %s: %v", key, err)
			}
			seedIssueAt(t, h, key, phase.Step)
			second, err := claim.AgentToken(testProject, key, "linter-2")
			if err != nil {
				t.Fatal(err)
			}
			mWorker := newLiveClaim(t, h, key, "linter")
			checker := newLiveClaim(t, h, key, "checker")
			reporter := liveClaimOnRole(t, h, key, second, "linter")
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				tt, okT := stored.TaskOf("t")
				m, okM := stored.TaskOf("m")
				if !okT || !okM {
					return fmt.Errorf("the plan holds t %t, m %t", okT, okM)
				}
				open, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range open {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				started := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
				start := func(task record.TaskID, id string, place int, role claim.Role, token claim.Token, entry int64, open bool) error {
					started = started.Add(time.Minute)
					when := started
					run, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.RunStart{
						Claim: token, StartedAt: when, Entry: record.RunEntry{Entry: entry, Task: fmt.Sprintf("Run step %d of task %s.", place, id)},
						Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: id, Step: place,
								Kind: record.PlaceStep, Role: string(role), Type: string(plan.TypeTesting), Agent: string(token), Generation: 1, StartedAt: &when}
						},
					})
					if err != nil || open {
						return err
					}
					_, _, err = records.EndRun(ctx, tx, run.Ref, "")
					return err
				}
				if err := start(tt.ID, "t", 2, "linter", second, 1, false); err != nil {
					return err
				}
				if tc.mRuns {
					if err := start(m.ID, "m", 1, "linter", mWorker.token, 2, true); err != nil {
						return err
					}
				}
				if err := start(tt.ID, "t", 1, "checker", checker.token, 1, true); err != nil {
					return err
				}
				// The plan version: t's linter step leaves its line; t's checker step is its one step.
				_, err = tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 2`, key)
				return err
			}); err != nil {
				t.Fatalf("seed the runs of %s: %v", key, err)
			}
			reporter.worksTask(t, supervise.RequestDeliver{ID: "outbox:linter-t", Task: "Run step 2 of task t.", Phase: phase.Step,
				Generation: 1, Entry: 1, Role: "linter", PlanTask: "t"})
			mWorker.worksTask(t, supervise.RequestDeliver{ID: "outbox:linter-m", Task: "Run step 1 of task m.", Phase: phase.Step,
				Generation: 1, Entry: 2, Role: "linter", PlanTask: "m"})
			checker.worksTask(t, supervise.RequestDeliver{ID: "outbox:checker-t", Task: "Run step 1 of task t.", Phase: phase.Step,
				Generation: 1, Entry: 1, Role: "checker", PlanTask: "t"})
			taskOf := func(id string) string {
				t.Helper()
				var state, kind string
				var position, pass int
				if err := h.store.Pool().QueryRow(ctx, `select state, running_kind, position, pass from plan_tasks
					where issue = $1 and generation = 1 and task = $2`, key, id).Scan(&state, &kind, &position, &pass); err != nil {
					t.Fatalf("read task %s: %v", id, err)
				}
				return fmt.Sprintf("%s %s/%d pass=%d", state, kind, position, pass)
			}
			before := map[string]string{"t": taskOf("t"), "m": taskOf("m")}
			from := map[string]liveClaim{"linter-2": reporter, "checker": checker, "linter": mWorker}[tc.from]
			written := lrWritten(t, h)
			beforeRow, beforeRowHeld := lrRow(t, h, key, "linter", "t", 0)
			resp := h.complete(HandoffCompleteRequest{GrantID: from.grant(t), Summary: "clean", Verdict: "pass", Commit: headSHA})
			after := map[string]string{"t": taskOf("t"), "m": taskOf("m")}
			if resp.Code != tc.wantCode {
				t.Fatalf("the report answered %d, want %d; body %s; t %q -> %q", resp.Code, tc.wantCode, resp.Body.String(), before["t"], after["t"])
			}
			for _, id := range []string{"t", "m"} {
				if id == tc.moved && after[id] == before[id] {
					t.Errorf("%s stands at %q as before; want its own worker's report of its step taken", id, after[id])
				}
				if id != tc.moved && after[id] != before[id] {
					t.Errorf("%s moved from %q to %q: no report of its step was taken", id, before[id], after[id])
				}
			}
			if got := lrWritten(t, h) - written; got != 0 {
				t.Errorf("the report wrote %d handoff records to Dispatch, want none: a deployment role's completion carries no report", got)
			}
			if tc.refusal == "" {
				return
			}
			body := resp.Body.String()
			words := "the linter's completion is not of the run of step 1 of task t of " + key + ", where the task stands; this completion changed nothing"
			if tc.refusal == "HANDOFF_NOT_THE_STEPS_WORKER" {
				words = string(second) + " is a claim of the linter of " + key + ", and " + string(mWorker.token) +
					" works its step: only that claim's completion reports the step; this completion changed nothing"
			}
			for _, w := range []string{`"code":"` + tc.refusal + `"`, words} {
				if !strings.Contains(body, w) {
					t.Errorf("the refusal = %s, want it to say %q", body, w)
				}
			}
			if keys := completionKeys(t, h, key); len(keys) != 0 {
				t.Errorf("completion keys = %q, want none: the core's refusal leaves the key unspent", keys)
			}
			if row, held := lrRow(t, h, key, "linter", "t", 0); held != beforeRowHeld || !reflect.DeepEqual(row, beforeRow) {
				t.Errorf("t's own (t, 0, linter) row changed from %+v (held %t) to %+v (held %t); want it untouched",
					beforeRow, beforeRowHeld, row, held)
			}
		})
	}
}
