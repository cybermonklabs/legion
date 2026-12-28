package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func seedTwoTasks(t *testing.T, h *harness, key string) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer-2", "tester"}, {"b", "implementer", "tester-2"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, at := range []struct {
			task        string
			place, pass int
		}{{"a", 2, 3}, {"b", 1, 1}} {
			task, _ := stored.TaskOf(at.task)
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutReturnCounts(ctx, tx, key, 1, at.task, record.ReturnCounts{Pass: at.pass}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	for _, run := range []struct {
		task  string
		place int
		role  claim.Role
	}{{"a", 2, claim.RoleTester}, {"b", 1, claim.RoleImplementer}} {
		token, err := claim.NewToken(testProject, key, run.role)
		if err != nil {
			t.Fatal(err)
		}
		ranStep(t, h, key, run.task, run.place, token, true)
	}
}

func seedReviewedTasks(t *testing.T, h *harness, key string, mReviews bool) {
	t.Helper()
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", Needs: []string{"a"}, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if mReviews {
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "m", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer-2"})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutReturnCounts(ctx, tx, key, 1, "a", record.ReturnCounts{Pass: 1})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}

func TestACompletionsKeyNamesItsTasksPhase(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-211"
	seedTwoTasks(t, h, key)
	seedIssueAt(t, h, key, phase.Implementing)

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.report("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:a:3:0::pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the tester's completion is of task a, at testing", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion applied %#v, want a completion of task a", applied[len(applied)-1])
	}

	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	refused := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Report: reviewer.report("review", 1)})
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "HANDOFF_NOT_CURRENT_PHASE") {
		t.Fatalf("the completion of the reviewer, which runs no step of %s = %d: %s, want 409 HANDOFF_NOT_CURRENT_PHASE", key, refused.Code, refused.Body)
	}
	if got := len(facts.recorded()); got != len(applied) {
		t.Fatalf("the reviewer's completion applied %d facts, want none", got-len(applied))
	}
}

func TestACompletionOfNoTaskOfItsPlanIsRefusedAndRecordsNothing(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-224"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer-2", "tester-2"}, {"b", "implementer-3", "tester-3"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Testing)

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"the tester's agent runs no step of any task of the plan of "+key+", so the completion completes no phase; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's completion of no task applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

func TestTheCompletionHookIsToldTheCompletingTask(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one = "LEGION-211", "LEGION-213"
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	tester := newLiveClaim(t, h, several, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}))

	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedIssueAt(t, h, one, phase.Testing)
	alone := newLiveClaim(t, h, one, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: alone.grant(t), Summary: "tests pass", Verdict: "pass", Report: alone.report("test", 1)}))

	if got, want := facts.completions(), []toldCompletion{{issue: several, task: "a"}, {issue: one, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v: the task whose step completed, a plan of one task's among them", got, want)
	}
}

func TestACompletionOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const delivered, waiting = "LEGION-213", "LEGION-214"
	for _, key := range []string{delivered, waiting} {
		seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2})
		seedIssueAt(t, h, key, phase.Testing)
	}
	since := time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetStepWait(ctx, tx, waiting, 1, "a", record.StepWaitAgent, &since)
	}); err != nil {
		t.Fatalf("mark task a of %s waiting for its agent: %v", waiting, err)
	}

	var named []string
	for _, key := range []string{delivered, waiting} {
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: tester.report("test", 1)}))
		applied := facts.recorded()
		fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
		if !ok {
			t.Fatalf("the tester's completion of %s applied %#v, want a completion", key, applied[len(applied)-1])
		}
		named = append(named, fact.Task)
	}
	if want := []string{"a", "a"}; !slices.Equal(named, want) {
		t.Fatalf("the completions named the tasks %q, want %q: the plan's one task", named, want)
	}
	if got, want := facts.completions(), []toldCompletion{{issue: delivered, task: "a"}, {issue: waiting, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

func ranStep(t *testing.T, h *harness, key, task string, place int, token claim.Token, open bool) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	stepPlace := record.TaskPlace{Kind: record.PlaceStep, Position: place}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), stepPlace, record.RunStart{Claim: token, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task, Step: place, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil || open {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the run of %s's task %s at step %d under %s: %v", key, task, place, token, err)
	}
}

func TestALateCompletionIsOfTheTaskOfItsClaimsLatestRun(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const one, several, reviewed, reviewedTwice = "LEGION-212", "LEGION-211", "LEGION-227", "LEGION-228"
	ctx, records := context.Background(), record.NewStore()
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 1, pass: 2})
	seedIssueAt(t, h, one, phase.Implementing)
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, several, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		tested, found, err := records.LatestRun(ctx, tx, several, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2})
		if err != nil || !found {
			return fmt.Errorf("read the run of a's tester's step: %v (found %t)", err, found)
		}
		_, _, err = records.EndRun(ctx, tx, tested.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("move task a of %s back to its implementer's step: %v", several, err)
	}
	seedIssueAt(t, h, reviewed, phase.Implementing)
	seedReviewedTasks(t, h, reviewed, false)
	seedIssueAt(t, h, reviewedTwice, phase.Implementing)
	seedReviewedTasks(t, h, reviewedTwice, true)

	for _, tc := range []struct {
		key           string
		role          claim.Role
		word, verdict string
		want          string
	}{
		{one, claim.RoleTester, "test", "pass", "handoff:" + one + ":1:1:1:tester:testing:a:2:0::pass"},
		{several, claim.RoleTester, "test", "pass", "handoff:" + several + ":1:1:1:tester:testing:a:3:0::pass"},
		{reviewed, claim.RoleReviewer, "review", "", "handoff:" + reviewed + ":1:1:1:reviewer:reviewing:a:1:0::"},
		{reviewedTwice, claim.RoleReviewer, "review", "", "handoff:" + reviewedTwice + ":1:1:1:reviewer:reviewing:a:1:0::"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			worker := newLiveClaim(t, h, tc.key, tc.role)
			if tc.key != several {
				ranStep(t, h, tc.key, "a", 2, worker.token, false)
			}
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: tc.key, Role: tc.role, Claim: worker.token, StepTask: "a", StepPlace: 2})
			}); err != nil {
				t.Fatalf("seed the %s's row of %s: %v", tc.role, tc.key, err)
			}
			written := worker.report(tc.word, 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "reported after the task moved", Verdict: tc.verdict,
				Report: written}))
			if got, want := completionKeys(t, h, tc.key), tc.want; len(got) != 1 || got[0] != want {
				t.Fatalf("the completion keys of %s = %q, want [%q]: the late completion is of task a, at the phase its run is of", tc.key, got, want)
			}
			applied := facts.recorded()
			if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" || fact.Role != tc.role {
				t.Fatalf("the %s's late completion of %s applied %#v, want its completion of task a", tc.role, tc.key, applied[len(applied)-1])
			}
		})
	}
	if got, want := facts.completions(), []toldCompletion{{issue: one, task: "a"}, {issue: several, task: "a"}, {issue: reviewed, task: "a"},
		{issue: reviewedTwice, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

func TestACompletionOfATaskWhoseAgentRunsNoStepIsKeyedByThatTask(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-219"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer", "tester-2"}, {"b", "implementer-2", "tester"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutReturnCounts(ctx, tx, key, 1, "b", record.ReturnCounts{Pass: 2})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Implementing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, StepTask: "b", StepPlace: 2}); err != nil {
			return err
		}
		return records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), "task b of "+key+" was stopped by its owner")
	}); err != nil {
		t.Fatalf("seed the tester's row of %s and stop task b: %v", key, err)
	}
	ranStep(t, h, key, "b", 2, tester.token, false)

	written := tester.report("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
	completion(t, h.complete(request))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:b:2:0::pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the tester's report is of task b, at the phase its run is of", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "b" {
		t.Fatalf("the tester's report of %s applied %#v, want a completion of task b", key, applied[len(applied)-1])
	}
	request.GrantID = tester.grant(t)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase testing of task b (pass 2 through it) with its test report was already received; this call changed nothing")
}

func TestACompletionOfADoneTaskWhileItsIssueRunsIsRefusedNamingTheTask(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-223"
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		needs             []string
		implementer, test claim.Agent
	}{{"a", nil, "implementer", "tester"}, {"b", []string{"a"}, "implementer-2", "tester-2"}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, b.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Implementing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the tester's row of %s: %v", key, err)
	}
	ranStep(t, h, key, "a", 2, tester.token, false)

	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"task a of "+key+" is done, so the tester runs no phase of it; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's report of done task a applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

func TestACompletionOfAPlanOfOneTaskIsKeyedByThePhaseItIsOf(t *testing.T) {
	t.Parallel()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-220"
	seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 2})
	seedIssueAt(t, h, key, phase.Testing)
	ranStep(t, h, key, "a", 2, freshSessionToken(t, key, claim.RoleTester), true)
	setIssue(t, h, key, func(issue *record.Issue) {
		issue.Phase = phase.AwaitingChildren
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Continue " + key + ". Phase: testing.", Reason: "its children are open",
			Since: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC), Children: []string{"LEGION-221"}}
	})

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.report("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
	completion(t, h.complete(request))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:a:2:0::pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the completion is keyed by the phase of the run it is of, not where its issue waits", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion of %s applied %#v, want a completion of task a", key, applied[len(applied)-1])
	}
	request.GrantID = tester.grant(t)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase testing of task a (pass 2 through it) with its test report was already received; this call changed nothing")
}

func TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	t.Parallel()
	h, facts, _ := newArchitectHarness(t, nil, nil)
	const one = "LEGION-216"
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedIssueAt(t, h, one, phase.Testing)
	tester := newLiveClaim(t, h, one, claim.RoleTester)
	ranStep(t, h, one, "a", 2, tester.token, true)

	moved := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing,
		Reason: "the suite needs a fix"}, nil)
	if moved.Code != http.StatusOK {
		t.Fatalf("the tester's move back of %s = %d: %s, want 200", one, moved.Code, moved.Body)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.BackwardMove); !ok || fact.Task != "a" {
		t.Fatalf("the tester's move back of %s applied %#v, want a move of task a", one, applied[len(applied)-1])
	}
}

func TestACompletionSentAgainIsRefusedNamingItsTask(t *testing.T) {
	t.Parallel()
	h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one = "LEGION-211", "LEGION-222"
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, several, phase.Implementing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 1})
	seedIssueAt(t, h, one, phase.Testing)

	for _, tc := range []struct{ name, key, counted, words string }{
		{"a plan of two tasks", several, "a:3", "the tester completion of phase testing of task a (pass 3 through it)"},
		{"a plan of one task", one, "a:1", "the tester completion of phase testing of task a (pass 1 through it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester := newLiveClaim(t, h, tc.key, claim.RoleTester)
			written := tester.report("test", 1)
			request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: written}
			completion(t, h.complete(request))
			if got, want := completionKeys(t, h, tc.key), "handoff:"+tc.key+":1:1:1:tester:testing:"+tc.counted+":0::pass"; len(got) != 1 || got[0] != want {
				t.Fatalf("the completion keys of %s = %q, want [%q]", tc.key, got, want)
			}
			request.GrantID = tester.grant(t)
			refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
				tc.words+" with its test report was already received; this call changed nothing")
		})
	}
}
