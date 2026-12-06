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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// seedTwoTasks gives key, at generation 1, an owner's plan of two tasks, each with the steps
// implementer and tester, named as record.NameAgents names them: task a's steps are of the agents
// implementer and tester, and it stands at its tester's step 2 at pass 3; task b's, the second
// agent of each role, have no name, and it stands at its implementer's step 1 at pass 1. The issue
// stands in implementing, where b works (the first phase of its running tasks in today's order).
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
	}{{"a", "implementer", "tester"}, {"b", "", ""}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, at := range []struct {
			task        string
			place, pass int
		}{{"a", 2, 3}, {"b", 1, 1}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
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
}

// A completion of an issue whose plan holds several tasks is of the task its claim's work names
// (record.ClaimTaskOf: here the plan task of the task its turn took): with task a at its tester's
// step and task b at its implementer's, while the issue stands in implementing, the tester's
// completion of a's work is keyed by a's phase, testing, and a's pass, never the issue's phase, and
// the fact names task a. A completion of a claim whose work names no task of the issue, the
// reviewer's, is refused HANDOFF_NOT_CURRENT_PHASE and nothing is applied. The key of a plan of one
// task stays as it was (TestTheCompletionKeyNamesTheTaskOfAnIssueWithPlanRows).
//
// The fault it catches is a completion keyed by, and so taken as, the issue's phase rather than
// its own task's (its control: the route's read of the plan's one task, which a plan of two
// refuses, and the issue's phase in the key).
func TestACompletionsKeyNamesItsTasksPhase(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-211"
	seedIssueAt(t, h, key, phase.Implementing)
	seedTwoTasks(t, h, key)

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	workingOn(t, h, tester.token, key, "a", 0)
	written := tester.writeHandoff("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:testing:a:3:"+written+":pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the tester's completion is of task a, at testing", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion applied %#v, want a completion of task a", applied[len(applied)-1])
	}

	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	refused := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", HandoffID: reviewer.writeHandoff("review", 1), HandoffVersion: 1})
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "HANDOFF_NOT_CURRENT_PHASE") {
		t.Fatalf("the completion of the reviewer, which runs no step of %s = %d: %s, want 409 HANDOFF_NOT_CURRENT_PHASE", key, refused.Code, refused.Body)
	}
	if got := len(facts.recorded()); got != len(applied) {
		t.Fatalf("the reviewer's completion applied %d facts, want none", got-len(applied))
	}
}

// A completion of no task of its issue's plan completes no phase of it, and is refused
// HANDOFF_NOT_CURRENT_PHASE before any fact, so nothing is recorded: the tester of LEGION-224 runs
// no step of either task of its plan, a at tester-2's step and b at implementer-3's, no phases row
// names its claim, and neither task merges, since no task needs the other, so no task of the plan
// is the completion's (completingTask). The issue stands in testing, the tester's own phase, so the
// refusal says that the tester's agent runs no step of any task, not that it runs no testing.
//
// The fault it catches is a completion of no task of the plan taken as the issue's own, as a run
// with no plan rows is (its control: the route's refusal of a completion of no task removed, under
// which the completion is applied naming no task).
func TestACompletionOfNoTaskOfItsPlanIsRefusedAndRecordsNothing(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-224"
	ctx, records := context.Background(), record.NewStore()
	seedIssueAt(t, h, key, phase.Testing)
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
		if err := records.MoveTask(ctx, tx, key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"the tester's agent runs no step of any task of the plan of "+key+", so the completion completes no phase; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's completion of no task applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

// The completion route tells the daemon's hook (Options.HandoffCompleted) the issue and the task
// whose step completed, so the read of GitHub the hook queues judges that task's pull request:
// with task a at its tester's step and task b at its implementer's, the tester's completion tells
// the hook task a. A completion of an issue whose plan holds one task tells the hook that task
// (TestACompletionOfAPlanOfOneTaskNamesItsTask).
//
// The fault it catches is a hook told the issue alone, so the read after a completion judges the
// task the implementer's phases row names rather than the one that completed (its control: the
// route telling the hook no task).
func TestTheCompletionHookIsToldTheCompletingTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one = "LEGION-211", "LEGION-213"
	seedIssueAt(t, h, several, phase.Implementing)
	seedTwoTasks(t, h, several)
	tester := newLiveClaim(t, h, several, claim.RoleTester)
	workingOn(t, h, tester.token, several, "a", 0)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}))

	seedIssueAt(t, h, one, phase.Testing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	alone := newLiveClaim(t, h, one, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: alone.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: alone.writeHandoff("test", 1), HandoffVersion: 1}))

	if got, want := facts.completions(), []toldCompletion{{issue: several, task: "a"}, {issue: one, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v: the task whose step completed, a plan of one task's among them", got, want)
	}
}

// The completion of an issue whose plan holds one task names that task, as the completion of a plan
// of several names the task of its step: the fact the route applies names it
// (intake.HandoffComplete.Task), and so does the daemon's hook (Options.HandoffCompleted), so the
// read of GitHub after the completion judges the pull request of the task the route read. Task a of
// LEGION-213 stands at its tester's step, its start delivered, so the tester runs that step; task a
// of LEGION-214 stands there waiting for its agent, so the tester runs no step, and its completion
// is of the task that merges, the plan's one task. An issue with no plan rows, LEGION-215, names
// none (the control).
//
// The fault it catches is a plan of one task read as no task, so its fact and the read after it
// name none and the read judges its task by the implementer's phases row (its control: the route
// naming no task for a plan of one task).
func TestACompletionOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const delivered, waiting, none = "LEGION-213", "LEGION-214", "LEGION-215"
	for _, key := range []string{delivered, waiting, none} {
		seedIssueAt(t, h, key, phase.Testing)
	}
	seedTaskPlan(t, h, delivered, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedTaskPlan(t, h, waiting, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	since := time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetStepWait(ctx, tx, waiting, 1, "a", record.StepWaitAgent, &since)
	}); err != nil {
		t.Fatalf("mark task a of %s waiting for its agent: %v", waiting, err)
	}

	var named []string
	for _, key := range []string{delivered, waiting, none} {
		tester := newLiveClaim(t, h, key, claim.RoleTester)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}))
		applied := facts.recorded()
		fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
		if !ok {
			t.Fatalf("the tester's completion of %s applied %#v, want a completion", key, applied[len(applied)-1])
		}
		named = append(named, fact.Task)
	}
	if want := []string{"a", "a", ""}; !slices.Equal(named, want) {
		t.Fatalf("the completions named the tasks %q, want %q: the plan's one task, and none for no plan rows", named, want)
	}
	if got, want := facts.completions(), []toldCompletion{{issue: delivered, task: "a"}, {issue: waiting, task: "a"}, {issue: none}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

// A completion can reach the route after its step ended: the daemon ends no turn when a task moves,
// so a tester whose task moved back to its implementer's step completes the run the move ended. Its
// completion is of the task of the step whose phases row stands on the entry its claim serves
// (record.ClaimTaskOf over the entry, record.PhaseRow.StepTask). The late completion of a plan of
// one task (LEGION-212) is taken, keyed by its issue's phase and its task's pass, and names its
// task; that of a plan of two tasks that no task needs, so that none merges (LEGION-211), is taken
// as task a's, which the row of its entry names, keyed by a's phase and a's pass.
//
// The fault it catches is a late completion read by a step its agent runs (its control: the route
// reading no phases row, which leaves the plan of two tasks no task, since none merges, and refuses
// its report HANDOFF_NOT_CURRENT_PHASE).
func TestALateCompletionIsOfTheTaskItsPhasesRowNames(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const one, several = "LEGION-212", "LEGION-211"
	ctx, records := context.Background(), record.NewStore()
	seedIssueAt(t, h, one, phase.Implementing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 1, pass: 2})
	seedIssueAt(t, h, several, phase.Implementing)
	seedTwoTasks(t, h, several)
	// Task a's tester's step ended: a moved back to its implementer's step, which runs.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.MoveTask(ctx, tx, several, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("move task a of %s back to its implementer's step: %v", several, err)
	}

	for _, tc := range []struct{ key, want string }{
		{one, "handoff:" + one + ":1:1:1:tester:implementing:a:2:%s:pass"},
		{several, "handoff:" + several + ":1:1:1:tester:implementing:a:3:%s:pass"},
	} {
		tester := newLiveClaim(t, h, tc.key, claim.RoleTester)
		workingOn(t, h, tester.token, tc.key, "", 1)
		// The row the start of a's tester's step raised, on the entry the tester's claim serves.
		if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPhase(ctx, tx, record.PhaseRow{Issue: tc.key, Role: claim.RoleTester, Claim: tester.token, Entry: 1, StepTask: "a", StepPlace: 2})
		}); err != nil {
			t.Fatalf("seed the tester's row of %s: %v", tc.key, err)
		}
		written := tester.writeHandoff("test", 1)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}))
		if got, want := completionKeys(t, h, tc.key), fmt.Sprintf(tc.want, written); len(got) != 1 || got[0] != want {
			t.Fatalf("the completion keys of %s = %q, want [%q]: the late completion is of task a, at the phase a stands in", tc.key, got, want)
		}
		applied := facts.recorded()
		if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
			t.Fatalf("the tester's late completion of %s applied %#v, want a completion of task a", tc.key, applied[len(applied)-1])
		}
	}
	if got, want := facts.completions(), []toldCompletion{{issue: one, task: "a"}, {issue: several, task: "a"}}; !slices.Equal(got, want) {
		t.Fatalf("the completion hook was told %+v, want %+v", got, want)
	}
}

// seedTwoTesters records key in testing with seedTwoTasks's plan, task b moved on to its tester's
// step beside a's, so both tasks' tester steps run: a's of the agent named for the role, `tester`,
// and b's of the role's second agent, which has no name, so both run on the tester's own claim. It
// answers that claim, live.
func seedTwoTesters(t *testing.T, h *harness, key string) liveClaim {
	t.Helper()
	seedIssueAt(t, h, key, phase.Testing)
	seedTwoTasks(t, h, key)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MoveTask(ctx, tx, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("move task b of %s on to its tester's step: %v", key, err)
	}
	return newLiveClaim(t, h, key, claim.RoleTester)
}

// putTesterRows writes, on the claim of token, the tester's phases row of the tester's step (step 2)
// of each task of key that entries names, on the entry it gives that task: the row the start of
// that step raised.
func putTesterRows(t *testing.T, h *harness, key string, token claim.Token, entries map[string]int64) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for task, entry := range entries {
			if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: token, Entry: entry,
				StepTask: task, StepPlace: 2}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the tester's rows of %s: %v", key, err)
	}
}

// wantTaskCompleted holds key's one completion to want, its key, and the fact the route applied to
// a completion of task.
func wantTaskCompleted(t *testing.T, h *harness, facts *factRecorder, key, want, task string) {
	t.Helper()
	if got := completionKeys(t, h, key); len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the completion is of task %s", key, got, want, task)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != task {
		t.Fatalf("the tester's completion of %s applied %#v, want a completion of task %s", key, applied[len(applied)-1], task)
	}
}

// A completion of a plan of several tasks is of the task its claim's work names, never of the
// step its agent's name runs: tasks a and b of LEGION-227 stand at their tester's steps, a's
// tester named for the role, `tester`, and b's with no name, so both run on the tester's own claim,
// whose token ends in the name of a's agent. The tester's completion of the work of b's step (the
// plan task of the task its turn took) is keyed by b's testing and b's pass, and the fact names b.
//
// The fault it catches is the completion's task read first from the running step of the agent its
// claim's token names (completingTask reading record.Issue.Running for that agent before the
// claim's work), under which this completion is keyed and applied as a's.
func TestACompletionIsOfTheTaskItsWorkNamesNotOfTheStepOfItsAgentsName(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-227"
	tester := seedTwoTesters(t, h, key)
	workingOn(t, h, tester.token, key, "b", 0)

	written := tester.writeHandoff("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}))
	wantTaskCompleted(t, h, facts, key, "handoff:"+key+":1:1:1:tester:testing:b:1:"+written+":pass", "b")
}

// A completion is of the entry its claim serves, and a task of a later entry queued on the claim
// in place of the task its turn took names nothing of it (completingWork): tasks a and b of
// LEGION-228 stand at their tester's steps, and the tester took a's task on entry 1, which a's
// tester row stands on. Then b's tester's step started, raising b's tester row to entry 2, and b's
// task waits on the claim unconfirmed. The tester's completion of the turn it took, of entry 1, is
// of a, the task of the row that entry names (record.ClaimTaskOf), level with it: it is taken,
// keyed by a's testing and a's pass, and the fact names a.
//
// The fault it catches is the plan task of the claim's pending task read whatever entry that task
// is of, under which this completion is of b, one entry behind b's row, and is refused
// HANDOFF_STALE_ENTRY.
func TestACompletionIsOfTheEntryItServesNotOfTheNextEntrysQueuedTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-228"
	ctx := context.Background()
	tester := seedTwoTesters(t, h, key)
	putTesterRows(t, h, key, tester.token, map[string]int64{"a": 1, "b": 2})
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	// deliver ends the turn the claim is in, which retires the task it held, and queues the task of
	// plan task task on entry, as the outbox sends a start's task.
	deliver := func(id, task string, entry int64) {
		t.Helper()
		if machine.Claim().State == supervise.StateWorking {
			if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
				t.Fatalf("end the tester's turn: %v", err)
			}
		}
		if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: tester.token, Task: "the task of " + task, ID: id, Generation: 1,
			PlanTask: task, Entry: entry}); err != nil {
			t.Fatalf("deliver %s's task of entry %d to the tester: %v", task, entry, err)
		}
	}
	deliver("outbox:a", "a", 1)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: tester.token, DeliveryID: "outbox:a"}); err != nil {
		t.Fatalf("start the turn of a's task: %v", err)
	}
	deliver("outbox:b", "b", 2)
	c := machine.Claim()
	if p := c.Pending; p == nil || !p.ConfirmedAt.IsZero() || p.Entry != 2 || p.PlanTask != "b" {
		t.Fatalf("the tester's delivery is %+v, want b's task of entry 2 pending and unconfirmed", p)
	}
	if c.ServingEntry() != 1 {
		t.Fatalf("the tester serves entry %d, want the 1 of a's task its turn took", c.ServingEntry())
	}

	written := tester.writeHandoff("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}))
	wantTaskCompleted(t, h, facts, key, "handoff:"+key+":1:1:1:tester:testing:a:3:"+written+":pass", "a")
}

// A completion is fenced by the row of the step it completes, never by another task's later row
// of its role (completionPosition.roleRow, record.PhaseRowAt): tasks a and b of LEGION-229 stand at
// their tester's steps, and the tester works a's task, of entry 1, which a's tester row stands on.
// b's tester's step started since, raising b's tester row to entry 2, and its task waits for a's
// turn to end. The tester's completion of a's work is level with a's row: it is taken, keyed by a's
// testing and a's pass, and the fact names a.
//
// The fault it catches is the fence read from the role's latest row whatever task the completion
// is of (roleRow reading record.RowNamingNoTask for a named task), under which this completion is
// read one entry behind b's row and refused HANDOFF_STALE_ENTRY.
func TestACompletionIsFencedByItsOwnTasksRowNotAnotherTasksLaterRow(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-229"
	tester := seedTwoTesters(t, h, key)
	workingOn(t, h, tester.token, key, "a", 1)
	putTesterRows(t, h, key, tester.token, map[string]int64{"a": 1, "b": 2})

	written := tester.writeHandoff("test", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}))
	wantTaskCompleted(t, h, facts, key, "handoff:"+key+":1:1:1:tester:testing:a:3:"+written+":pass", "a")
}

// A completion of a task of a plan of several whose agent runs no step is keyed and judged where
// that task stands (record.StandingOfTask), never where the issue stands: task a of LEGION-219
// stands at its implementer's step, so the issue stands in implementing, and task b was stopped at
// its tester's step at pass 2, which holds b from testing for the stop. The tester's report of the
// run the stop ended, which the tester's phases row of the entry its claim serves names as b's, is
// keyed by b's standing, held, and b's pass, and names task b; sent again, it is refused in words
// that name held and task b.
//
// The fault it catches is a completion of a task whose agent runs no step read at the issue's
// phase, so its key and its phase checks are those of another task's step (its control:
// handoffPosition leaving pos.issue the issue itself for a plan of several tasks, in place of
// record.StandingOfTask, under which the completion is keyed implementing).
func TestACompletionOfATaskWhoseAgentRunsNoStepIsKeyedWhereThatTaskStands(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-219"
	ctx, records := context.Background(), record.NewStore()
	seedIssueAt(t, h, key, phase.Implementing)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		implementer, test claim.Agent
	}{{"a", "implementer", "tester"}, {"b", "", ""}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutReturnCounts(ctx, tx, key, 1, "b", record.ReturnCounts{Pass: 2})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	workingOn(t, h, tester.token, key, "", 1)
	// The row the start of b's tester's step raised, on the entry the tester's claim serves; then
	// the owner's stop of b, which keeps b at that step.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, Entry: 1, StepTask: "b", StepPlace: 2}); err != nil {
			return err
		}
		return records.StopTask(ctx, tx, key, 1, "b", "task b of "+key+" was stopped by its owner")
	}); err != nil {
		t.Fatalf("seed the tester's row of %s and stop task b: %v", key, err)
	}

	written := tester.writeHandoff("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}
	completion(t, h.complete(request))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:held:b:2:"+written+":pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: the tester's report is of task b, which its stop holds", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "b" {
		t.Fatalf("the tester's report of %s applied %#v, want a completion of task b", key, applied[len(applied)-1])
	}
	request.GrantID = tester.grant(t)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase held of task b (pass 2 through it) naming handoff record "+written+" (test version 1) was already received; this call changed nothing")
}

// A completion of a task that is done, while its issue still runs another task, is refused
// HANDOFF_NOT_CURRENT_PHASE in words that name that task, and nothing is recorded: the route's
// refusal of a done issue (CHECK_LOOK_NOT_SERVED) reads the issue's own phase, never where the task
// stands. Task a of LEGION-223, which task b needs, is done at its tester's step; b runs its
// implementer's step, so the issue stands in implementing; and the tester's late report of a, which
// the tester's phases row of the entry its claim serves names as a's, is refused naming task a.
//
// The fault it catches is the done refusal read on the completing task's standing, which answers
// that the issue is done while it runs (its control: the route's done refusal reading the task's
// standing again).
func TestACompletionOfADoneTaskWhileItsIssueRunsIsRefusedNamingTheTask(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-223"
	ctx, records := context.Background(), record.NewStore()
	seedIssueAt(t, h, key, phase.Implementing)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, task := range []struct {
		id                string
		needs             []string
		implementer, test claim.Agent
	}{{"a", nil, "implementer", "tester"}, {"b", []string{"a"}, "", ""}} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".", Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation", Agent: task.implementer},
			record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: 2, Role: "tester", Type: "testing", Agent: task.test})
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, key, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	workingOn(t, h, tester.token, key, "", 1)
	// The row the start of a's tester's step raised, on the entry the tester's claim serves.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token, Entry: 1, StepTask: "a", StepPlace: 2})
	}); err != nil {
		t.Fatalf("seed the tester's row of %s: %v", key, err)
	}

	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"task a of "+key+" is done, so the tester runs no phase of it; this completion changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the tester's report of done task a applied %#v, want no fact", got)
	}
	if got := completionKeys(t, h, key); len(got) != 0 {
		t.Fatalf("the completion keys of %s = %q, want none", key, got)
	}
}

// An issue whose plan holds one task is keyed and answered at its own phase and hold, as before
// tasks, wherever its task stands: LEGION-220 waits in awaiting_children holding the start of its
// task a's tester's step, where a stands at pass 2, and the tester's completion is keyed by
// awaiting_children, as the release before keyed it, names task a and is taken; sent again, it is
// refused in words that name awaiting_children.
//
// The fault it catches is a plan of one task read at its task's own phase, testing, so its key and
// its phase checks leave the issue's (its control: the route reading the task's phase with no rule
// of a plan of one task and none of a wait on children).
func TestACompletionOfAPlanOfOneTaskIsKeyedWhereItsIssueStands(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-220"
	ctx := context.Background()
	seedIssueAt(t, h, key, phase.Testing)
	seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 2})
	// The move into awaiting_children writes a plan of one task's wait on the issue alone, holding
	// the start of the step its task stands at.
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Phase = phase.AwaitingChildren
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Continue " + key + ". Phase: testing.", Reason: "its children are open",
			Since: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC), Children: []string{"LEGION-221"}}
		return records.PutIssue(ctx, tx, *issue)
	}); err != nil {
		t.Fatalf("move %s into awaiting_children: %v", key, err)
	}

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.writeHandoff("test", 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}
	completion(t, h.complete(request))
	if got, want := completionKeys(t, h, key), "handoff:"+key+":1:1:1:tester:awaiting_children:a:2:"+written+":pass"; len(got) != 1 || got[0] != want {
		t.Fatalf("the completion keys of %s = %q, want [%q]: a plan of one task is keyed by its issue's phase", key, got, want)
	}
	applied := facts.recorded()
	if fact, ok := applied[len(applied)-1].(intake.HandoffComplete); !ok || fact.Task != "a" {
		t.Fatalf("the tester's completion of %s applied %#v, want a completion of task a", key, applied[len(applied)-1])
	}
	request.GrantID = tester.grant(t)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase awaiting_children of task a (pass 2 through it) naming handoff record "+written+" (test version 1) was already received; this call changed nothing")
}

// A phase worker's move back is of the task of its own step for a plan of any count of tasks, one
// among them (taskOfClaim): the tester of LEGION-216, whose plan's one task a stands at the tester's
// step, moves it back, and the fact names task a. The move of an issue with no plan rows,
// LEGION-217, names none (the control).
//
// The fault it catches is the move of a plan of one task read as no task's, so its fact names none
// (its control: the route reading no task for a plan of one task).
func TestAWorkersMoveBackOfAPlanOfOneTaskNamesItsTask(t *testing.T) {
	h, facts, _ := newArchitectHarness(t, nil, nil)
	const one, none = "LEGION-216", "LEGION-217"
	seedIssueAt(t, h, one, phase.Testing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2})
	seedIssueAt(t, h, none, phase.Testing)
	testers := map[string]liveClaim{one: newLiveClaim(t, h, one, claim.RoleTester), none: newLiveClaim(t, h, none, claim.RoleTester)}

	for _, tc := range []struct{ key, want string }{{one, "a"}, {none, ""}} {
		moved := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: testers[tc.key].grant(t), To: phase.Implementing,
			Reason: "the suite needs a fix"}, nil)
		if moved.Code != http.StatusOK {
			t.Fatalf("the tester's move back of %s = %d: %s, want 200", tc.key, moved.Code, moved.Body)
		}
		applied := facts.recorded()
		if fact, ok := applied[len(applied)-1].(intake.BackwardMove); !ok || fact.Task != tc.want {
			t.Fatalf("the tester's move back of %s applied %#v, want a move of task %q", tc.key, applied[len(applied)-1], tc.want)
		}
	}
}

// A completion sent again under its key is refused HANDOFF_ALREADY_RECORDED in words that name its
// task, since the pass the refusal counts is that task's own (completionPosition): with task a of
// LEGION-211 at its tester's step at pass 3 and task b at its implementer's at pass 1, the tester's
// completion sent again is refused naming task a, a's phase and a's pass, and nothing of b. The plan
// of LEGION-222 holds one task, a, at its tester's step at pass 1, and its completion sent again is
// refused naming task a too: the one change of these words an issue of one task sees. The
// completion of LEGION-215, which has no plan rows, sent again is refused in the words it was
// before plans.
//
// The fault it catches is a refusal that tells one task's pass as the issue's, so the worker reading
// it cannot say whose pass it was (its control: the task left out of the refusal's words).
func TestACompletionSentAgainIsRefusedNamingItsTask(t *testing.T) {
	h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const several, one, none = "LEGION-211", "LEGION-222", "LEGION-215"
	seedIssueAt(t, h, several, phase.Implementing)
	seedTwoTasks(t, h, several)
	seedIssueAt(t, h, one, phase.Testing)
	seedTaskPlan(t, h, one, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 1})
	seedIssueAt(t, h, none, phase.Testing)

	for _, tc := range []struct{ name, key, counted, words string }{
		{"a plan of two tasks", several, "a:3", "the tester completion of phase testing of task a (pass 3 through it)"},
		{"a plan of one task", one, "a:1", "the tester completion of phase testing of task a (pass 1 through it)"},
		{"control: no plan rows", none, "0", "the tester completion of phase testing (pass 0 through it)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester := newLiveClaim(t, h, tc.key, claim.RoleTester)
			if tc.key == several {
				workingOn(t, h, tester.token, tc.key, "a", 0)
			}
			written := tester.writeHandoff("test", 1)
			request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}
			completion(t, h.complete(request))
			if got, want := completionKeys(t, h, tc.key), "handoff:"+tc.key+":1:1:1:tester:testing:"+tc.counted+":"+written+":pass"; len(got) != 1 || got[0] != want {
				t.Fatalf("the completion keys of %s = %q, want [%q]", tc.key, got, want)
			}
			request.GrantID = tester.grant(t)
			refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
				tc.words+" naming handoff record "+written+" (test version 1) was already received; this call changed nothing")
		})
	}
}

// A completion the release before recorded, sent again after the upgrade, is answered
// HANDOFF_ALREADY_RECORDED and moves nothing, whatever that release keyed it by: the plan of
// LEGION-226 holds one task, a, at its tester's step at pass 1, and the processed events hold the
// key the release before's route gave the tester's completion of it, written as that release's
// intake writes it (record's MarkProcessed, by plain SQL): the issue, its tree's and its own
// generation, the serving run, the role, the issue's phase, the task and its pass, the handoff
// record and the verdict, where a plan with rows puts its task before the pass. The same
// completion through this release's route is refused naming task a, applies no fact, tells the
// completion hook nothing, and records no key of its own.
//
// The fault it catches is a completion key this release spells otherwise for a plan of one task, so
// a completion the release before took is taken a second time and moves its task again (its
// control: answerCompletion's key naming the task as `task-a` rather than `a`, its counted, under
// which the completion is answered 200 and applied).
func TestACompletionRecordedBeforeTheReleaseIsAnsweredAlreadyRecorded(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-226"
	seedIssueAt(t, h, key, phase.Testing)
	seedTaskPlan(t, h, key, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 1})

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	written := tester.writeHandoff("test", 1)
	before := "handoff:" + key + ":1:1:1:tester:testing:a:1:" + written + ":pass"
	if _, err := h.store.Pool().Exec(context.Background(), `insert into processed_events (source, event_id) values ('api', $1)`, before); err != nil {
		t.Fatalf("record the release before's completion of %s: %v", key, err)
	}

	refusedSaying(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", HandoffID: written, HandoffVersion: 1}),
		http.StatusConflict, "HANDOFF_ALREADY_RECORDED",
		"the tester completion of phase testing of task a (pass 1 through it) naming handoff record "+written+" (test version 1) was already received; this call changed nothing")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the completion the release before recorded applied %#v, want no fact", got)
	}
	if got := facts.completions(); len(got) != 0 {
		t.Fatalf("the completion the release before recorded told the hook %+v, want nothing", got)
	}
	if got := completionKeys(t, h, key); len(got) != 1 || got[0] != before {
		t.Fatalf("the completion keys of %s = %q, want only the release before's [%q]", key, got, before)
	}
}
