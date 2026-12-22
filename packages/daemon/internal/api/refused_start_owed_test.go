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
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const refusedStartIssue = "LEGION-209"

// returnedToARefusedStart drives a return onto a step that needs an unlisted model. Task a of
// LEGION-209 stands at step 2, after first's run ended. When next reports a failure and returns
// to step 1, the engine opens first's new run only if its model is listed.
func returnedToARefusedStart(t *testing.T, modelListed bool) (*harness, liveClaim) {
	t.Helper()
	key := refusedStartIssue
	const firstModel = "first-test-model"
	models := []string{"another-test-model"}
	if modelListed {
		models = append(models, firstModel)
	}
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: plan.BuiltinRoles(), Models: models}})
	ctx := t.Context()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
		// A plan of two tasks: the seed of the issue places the one task of a plan of one itself, and
		// opens its runs (recordtest.SeedAt), where a plan of several stands as the test wrote it.
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "first", Type: plan.TypeTesting, Agent: "first"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "next", Type: plan.TypeTesting, Agent: "next"},
			{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "next", Type: plan.TypeTesting, Agent: "next-m"},
		}
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{
			{Issue: key, Generation: 1, PlanVersion: 1, Role: "first", Type: plan.TypeTesting, Model: firstModel, Prompt: "Test the change first."},
			{Issue: key, Generation: 1, PlanVersion: 1, Role: "next", Type: plan.TypeTesting, Prompt: "Test the change next."},
		})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
	first := newLiveClaim(t, h, key, "first")
	next := newLiveClaim(t, h, key, "next")
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s holds no task a", key)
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
		start := func(place int, role claim.Role, token claim.Token, entry int64, ends bool) error {
			started = started.Add(time.Minute)
			when := started
			run, err := records.StartRun(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: place}, record.RunStart{
				Claim: token, StartedAt: when, Entry: record.RunEntry{Entry: entry, Task: fmt.Sprintf("Run step %d of task a.", place)},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "a", Step: place,
						Kind: record.PlaceStep, Role: string(role), Type: string(plan.TypeTesting), Agent: string(token), Generation: 1, StartedAt: &when}
				},
			})
			if err != nil || !ends {
				return err
			}
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
			return err
		}
		if err := start(1, "first", first.token, 1, true); err != nil {
			return err
		}
		return start(2, "next", next.token, 2, false)
	}); err != nil {
		t.Fatalf("seed the runs of %s: %v", key, err)
	}
	first.worksTask(t, supervise.RequestDeliver{ID: "outbox:first-a", Task: "Run step 1 of task a.", Phase: phase.Step,
		Generation: 1, Entry: 1, Role: "first", PlanTask: "a"})
	next.worksTask(t, supervise.RequestDeliver{ID: "outbox:next-a", Task: "Run step 2 of task a.", Phase: phase.Step,
		Generation: 1, Entry: 2, Role: "next", PlanTask: "a"})
	returnTo := 1
	if answer := h.complete(HandoffCompleteRequest{GrantID: next.grant(t), Summary: "next fails a", Verdict: "fail",
		Commit: headSHA, ReturnTo: &returnTo}); answer.Code != http.StatusOK {
		t.Fatalf("next's fail naming step 1 = %d %s, want 200", answer.Code, answer.Body)
	}
	var errors int
	var lastError string
	if err := h.store.Pool().QueryRow(ctx, `select count(*), coalesce(max(last_error), '') from core_start_errors where issue = $1`, key).Scan(&errors, &lastError); err != nil {
		t.Fatalf("read the start errors of %s: %v", key, err)
	}
	if want := map[bool]int{false: 1, true: 0}[modelListed]; errors != want {
		t.Fatalf("the start errors of %s after the return = %d, want %d", key, errors, want)
	}
	if !modelListed {
		if !strings.Contains(lastError, "whose model "+firstModel+" the deployment no longer lists") {
			t.Fatalf("the refused start of %s = %q, want it to name the missing model %s", key, lastError, firstModel)
		}
		return h, first
	}
	// The start that ran opened first's run of the raised entry and queued its task: the claim takes
	// that task, as its turn does, so it serves the run the owed answer reads.
	var entry int64
	if err := h.store.Pool().QueryRow(ctx, `select entry from step_starts
		where issue = $1 and task = 'a' and kind = 'step' and place = 1 and run = 'open'`, key).Scan(&entry); err != nil {
		t.Fatalf("read the entry of first's new run of %s: %v", key, err)
	}
	first.worksTask(t, supervise.RequestDeliver{ID: "outbox:first-a-again", Task: "Run step 1 of task a.", Phase: phase.Step,
		Generation: 1, Entry: entry, Role: "first", PlanTask: "a"})
	return h, first
}

// A start the engine refused supersedes the run first's claim completes, so the core refuses that
// completion 409 HANDOFF_RUN_SUPERSEDED (rule 7a), and the owed route tells the claim it owes
// nothing, before the completion and after: no reminder asks again for a completion the core
// refuses at every turn's end. When the deployment lists the model, the start runs, the claim
// owes its step, and Legion takes the completion of the new run.
func TestARefusedStartsClaimOwesNothing(t *testing.T) {
	for _, modelListed := range []bool{false, true} {
		name := "the deployment does not list first's model, so its refused start supersedes its run"
		if modelListed {
			name = "control: the deployment lists first's model, so its claim owes its step"
		}
		t.Run(name, func(t *testing.T) {
			h, first := returnedToARefusedStart(t, modelListed)
			standing := func() string {
				var state, kind string
				var position, pass int
				if err := h.store.Pool().QueryRow(t.Context(), `select state, coalesce(running_kind::text, ''), coalesce(position, 0), pass
					from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, refusedStartIssue).Scan(&state, &kind, &position, &pass); err != nil {
					t.Fatalf("read task a: %v", err)
				}
				return fmt.Sprintf("%s %s/%d pass=%d", state, kind, position, pass)
			}
			processed := func() int {
				var n int
				if err := h.store.Pool().QueryRow(t.Context(),
					`select count(*) from processed_events where source = 'api' and event_id like 'handoff:' || $1 || ':%'`, refusedStartIssue).Scan(&n); err != nil {
					t.Fatalf("count the processed completions of %s: %v", refusedStartIssue, err)
				}
				return n
			}

			if owed := first.owed(t); owed.Owes != modelListed {
				t.Fatalf("first's claim owes %t (%q) after the return, want %t", owed.Owes, owed.Work, modelListed)
			}
			before, processedBefore := standing(), processed()
			answer := h.complete(HandoffCompleteRequest{GrantID: first.grant(t), Summary: "first on a", Verdict: "pass", Commit: headSHA})
			var failure Failure
			_ = json.Unmarshal(answer.Body.Bytes(), &failure)
			after, processedAfter := standing(), processed()
			if modelListed {
				// The run first's started step opened completes: a leaves step 1, and the route marks
				// the completion processed. Any refusal, HANDOFF_NOT_CURRENT_STEP among them, fails here.
				if answer.Code != http.StatusOK || after == before || processedAfter != processedBefore+1 {
					t.Fatalf("first's pass of the run its started step opened = %d %s; a %s -> %s, processed %d -> %d; want 200, a moved on and the completion processed",
						answer.Code, answer.Body, before, after, processedBefore, processedAfter)
				}
				return
			}
			if answer.Code != http.StatusConflict || failure.Code != "HANDOFF_RUN_SUPERSEDED" ||
				!strings.Contains(failure.Error, "that run is superseded") {
				t.Fatalf("first's pass of its superseded run = %d %s, want 409 HANDOFF_RUN_SUPERSEDED", answer.Code, answer.Body)
			}
			if owed := first.owed(t); owed.Owes {
				t.Fatalf("after the refusal first's claim owes %q, want nothing", owed.Work)
			}
		})
	}
}

// RefusedStarts reads the starts the engine refused that the core still owes, which the owed route
// reads (completionPosition.stands): first's start at task a's step 1, of the entry the core owes,
// and nothing where the deployment lists the model and the start ran.
func TestRefusedStartsNamesTheOwedStart(t *testing.T) {
	for _, modelListed := range []bool{false, true} {
		name := "a refused start"
		if modelListed {
			name = "control: a start that ran"
		}
		t.Run(name, func(t *testing.T) {
			h, _ := returnedToARefusedStart(t, modelListed)
			var refused []workflowcore.RefusedStart
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, refusedStartIssue)
				if err != nil || issue == nil {
					return fmt.Errorf("read %s: %w", refusedStartIssue, err)
				}
				refused, err = workflowcore.RefusedStarts(ctx, tx, records, *issue)
				return err
			}); err != nil {
				t.Fatalf("read the refused starts of %s: %v", refusedStartIssue, err)
			}
			if modelListed {
				if len(refused) != 0 {
					t.Fatalf("the refused starts of %s = %+v, want none: the deployment lists first's model", refusedStartIssue, refused)
				}
				return
			}
			step1 := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			if len(refused) != 1 || refused[0].Task != "a" || refused[0].Role != "first" ||
				refused[0].Place != step1 || refused[0].Entry < 2 {
				t.Fatalf("the refused starts of %s = %+v, want first's start at step 1 of task a, of an entry above 1",
					refusedStartIssue, refused)
			}
		})
	}
}
