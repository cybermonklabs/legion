package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// Task a of LEGION-208 tests an implemented input with its own pull request open. Task z runs next
// at its own step 1. The next claim fails or passes a's ended step 2 while a runs step 1, or fails
// step 2 while a waits for its agent. The core refuses the completion
// 409 HANDOFF_NOT_CURRENT_STEP, unspent: a stays where it
// stands with no pass counted, no defect is recorded, nothing is queued, no event is marked
// processed, and the owed route tells the claim it owes nothing, before the completion and after.
//
// The fault it catches is the core reading the completion current by its phase alone, or by z
// running next: the fail sends a back with its pass raised, and the pass moves it on; and the owed
// route reading `next` current by z, so a refused claim is reminded at every turn's end.
// The controls report while a stands at step 2 with the reporter's run open: the claim owes its
// step, the fail returns a to step 2 with its pass raised, and the pass moves a on; each is taken
// and marked processed.
func TestAnotherPlacesCompletionIsRefusedUnspent(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		name    string
		verdict string
		current bool
		// waits holds a's start at step 2 for its agent (record.StepWaitAgent): its next run there is
		// open, but a has no current run while it waits, whatever z runs.
		waits bool
	}{
		{name: "the fail of a's ended step-2 run while a stands at step 1", verdict: "fail"},
		{name: "its pass", verdict: "pass"},
		{name: "the fail of a's step-2 run while a waits for its agent there", verdict: "fail", current: true, waits: true},
		{name: "control: the fail while a stands at step 2", verdict: "fail", current: true},
		{name: "control: the pass while a stands at step 2", verdict: "pass", current: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roles := plan.BuiltinRoles()
			roles["other"] = plan.RoleDef{Name: "other", Type: plan.TypeTesting}
			roles["next"] = plan.RoleDef{Name: "next", Type: plan.TypeTesting}
			h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: roles}})
			ctx := t.Context()
			at := 1
			if tc.current {
				at = 2
			}
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: "owner", GivenAt: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", Needs: []string{"input"}, State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: at}},
					{Issue: key, Generation: 1, Task: "input", PlanVersion: 1, BlockText: "Implement the input.",
						State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a", "z"}, State: record.TaskWaiting},
					{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "other", Type: plan.TypeTesting, Agent: "other"},
					{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "next", Type: plan.TypeTesting, Agent: "next"},
					{Issue: key, Generation: 1, Task: "input", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "other", Type: plan.TypeTesting, Agent: "other"},
					{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "next", Type: plan.TypeTesting, Agent: "next-2"},
				}
				return putReportPlacePlan(ctx, tx, version, tasks, steps)
			}); err != nil {
				t.Fatalf("seed the plan of %s: %v", key, err)
			}
			seedIssueAt(t, h, key, phase.Step)
			reporter := newLiveClaim(t, h, key, "next")
			otherWorker := newLiveClaim(t, h, key, "other")
			zToken, err := claim.AgentToken(testProject, key, "next-2")
			if err != nil {
				t.Fatal(err)
			}
			zWorker := liveClaimOnRole(t, h, key, zToken, "next")
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				stored, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				a, okA := stored.TaskOf("a")
				z, okZ := stored.TaskOf("z")
				if !okA || !okZ {
					return fmt.Errorf("the plan holds a %t, z %t", okA, okZ)
				}
				branch, err := records.AssignTaskBranch(ctx, tx, a.ID)
				if err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
					Branch: branch, HeadSHA: headSHA, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
					return err
				}
				started := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
				start := func(task record.TaskID, id string, place int, role claim.Role, token claim.Token, entry int64) (record.Run, error) {
					started = started.Add(time.Minute)
					when := started
					return records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.RunStart{
						Claim: token, StartedAt: when, Entry: record.RunEntry{Entry: entry, Task: fmt.Sprintf("Run step %d of task %s.", place, id)},
						Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: id, Step: place,
								Kind: record.PlaceStep, Role: string(role), Type: string(plan.TypeTesting), Agent: string(token), Generation: 1, StartedAt: &when}
						},
					})
				}
				run, err := start(a.ID, "a", 2, "next", reporter.token, 1)
				if err != nil {
					return err
				}
				if !tc.current {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if _, err := start(a.ID, "a", 1, "other", otherWorker.token, 1); err != nil {
						return err
					}
				}
				if _, err = start(z.ID, "z", 1, "next", zWorker.token, 2); err != nil || !tc.waits {
					return err
				}
				since := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
				return records.SetStepWait(ctx, tx, key, 1, "a", record.StepWaitAgent, &since)
			}); err != nil {
				t.Fatalf("seed the runs of %s: %v", key, err)
			}
			reporter.worksTask(t, supervise.RequestDeliver{ID: "outbox:next-a", Task: "Run step 2 of task a.", Phase: phase.Step,
				Generation: 1, Entry: 1, Role: "next", PlanTask: "a"})
			if !tc.current {
				otherWorker.worksTask(t, supervise.RequestDeliver{ID: "outbox:other-a", Task: "Run step 1 of task a.", Phase: phase.Step,
					Generation: 1, Entry: 1, Role: "other", PlanTask: "a"})
			}
			zWorker.worksTask(t, supervise.RequestDeliver{ID: "outbox:next-z", Task: "Run step 1 of task z.", Phase: phase.Step,
				Generation: 1, Entry: 2, Role: "next", PlanTask: "z"})

			count := func(query string, args ...any) int {
				var n int
				if err := h.store.Pool().QueryRow(ctx, query, args...).Scan(&n); err != nil {
					t.Fatalf("count %q: %v", query, err)
				}
				return n
			}
			taskA := func() string {
				var state, kind string
				var position, pass int
				if err := h.store.Pool().QueryRow(ctx, `select state, coalesce(running_kind::text, ''), coalesce(position, 0), pass
					from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, key).Scan(&state, &kind, &position, &pass); err != nil {
					t.Fatalf("read task a: %v", err)
				}
				return fmt.Sprintf("%s %s/%d pass=%d", state, kind, position, pass)
			}
			processed := func() int {
				return count(`select count(*) from processed_events where source = 'api' and event_id like 'handoff:' || $1 || ':%'`, key)
			}
			outbox := func() int { return count(`select count(*) from outbox`) }
			grant := reporter.grant(t)
			before, processedBefore, outboxBefore := taskA(), processed(), outbox()
			// The owed route reads rule 9a as the core does: the claim of a's own current run owes its
			// step, and the claim of another place's run, or of a task waiting for its agent, owes
			// nothing, whatever z runs.
			refused := !tc.current || tc.waits
			if owed := reporter.owed(t); owed.Owes == refused {
				t.Fatalf("before the completion the next's claim owes %t (%q), want %t", owed.Owes, owed.Work, !refused)
			}

			answer := h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "next on a", Verdict: tc.verdict, Commit: headSHA})

			after := taskA()
			switch {
			case refused:
				var failure Failure
				if err := json.Unmarshal(answer.Body.Bytes(), &failure); err != nil {
					t.Fatalf("decode the answer %d %s to next's %s: %v", answer.Code, answer.Body, tc.verdict, err)
				}
				words := fmt.Sprintf("the next's completion is not of the run of step %d of task a of LEGION-208, where the task stands; "+
					"this completion changed nothing: end this turn without completing; the daemon sends you any next task itself", at)
				if answer.Code != http.StatusConflict || failure.Code != "HANDOFF_NOT_CURRENT_STEP" || !strings.Contains(failure.Error, words) {
					t.Fatalf("next's %s of a's step 2 while a stands at step %d = %d %s, want 409 HANDOFF_NOT_CURRENT_STEP saying %q; a %s then %s",
						tc.verdict, at, answer.Code, answer.Body, words, before, after)
				}
				if want := fmt.Sprintf("running step/%d pass=0", at); after != before || before != want {
					t.Fatalf("task a was %s and is %s after the refusal, want %s, no pass counted", before, after, want)
				}
				if n := count(`select count(*) from defects where issue = $1`, key); n != 0 {
					t.Fatalf("the refusal recorded %d defects, want none", n)
				}
				if n := outbox(); n != outboxBefore {
					t.Fatalf("the refusal queued %d outbox rows, want none", n-outboxBefore)
				}
				if n := processed(); n != processedBefore {
					t.Fatalf("the refusal marked %d completions processed, want none: its key is unspent", n-processedBefore)
				}
				// A refused completion that the owed route still asks for would be reminded and
				// refused again at every turn's end.
				if owed := reporter.owed(t); owed.Owes {
					t.Fatalf("after the refusal the next's claim owes %q, want nothing", owed.Work)
				}
			case tc.verdict == "fail":
				// a's line has no step of the type implementation before step 2, so its fail returns a
				// to step 2 with its pass raised.
				if n := processed(); answer.Code != http.StatusOK || after != "running step/2 pass=1" || n != processedBefore+1 {
					t.Fatalf("next's fail of the step a stands at = %d %s, a %s then %s, processed %d then %d; want 200, a running at step 2 with pass 1 and the completion processed",
						answer.Code, answer.Body, before, after, processedBefore, n)
				}
			default:
				if n := processed(); answer.Code != http.StatusOK || after == before || n != processedBefore+1 {
					t.Fatalf("next's pass of the step a stands at = %d %s, a %s then %s, processed %d then %d; want 200, a moved on and the completion processed",
						answer.Code, answer.Body, before, after, processedBefore, n)
				}
			}
		})
	}
}
