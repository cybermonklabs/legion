package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownStepTask is one task of ownStepHarness's plan of LEGION-209: its id, the role and the agent of
// each of its steps in order, where it stands and its state there (running, held or stopped). Each
// task merges, so it has a retro, whose agent is that of its last step of the type implementation.
type ownStepTask struct {
	id    string
	steps [][2]string
	place record.TaskPlace
	state record.TaskState
}

// ownStepHarness is the harness with the daemon's own workflow engine applying the routes' facts,
// beside a recorder of them, and LEGION-209, a child of LEGION-208, standing at at with hold, whose
// plan holds tasks, each moved to its place and then held or stopped as its state says. rows are
// phases rows of LEGION-209, each written naming the claim of role. That claim, the role's own
// (claim.NewToken), is registered and ready; where given is above 0 or planTask is set, a task of
// entry given naming plan task planTask is delivered to it and a turn confirms it, so the claim was
// given that entry (supervise.Claim.GivenEntry) and its work names that plan task, or none where
// planTask is "". Then a retry reaches it: where planTask is "" it is stopped by the operator, so
// it is retired; otherwise its process is found gone and the runtime refuses each relaunch, so it
// fails, still holding that task (an operator's stop retires the task it holds, and with it the
// plan task its work names).
func ownStepHarness(t *testing.T, at phase.Phase, hold *record.Hold, role claim.Role, tasks []ownStepTask,
	rows []record.PhaseRow, given int64, planTask string) (*harness, *factRecorder, claim.Token) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: steps},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: steps, Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers: []intake.Handler{engine, facts},
	}).Handler

	const root, key = "LEGION-208", "LEGION-209"
	parent := root
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
	token, _ := h.launchIn(root, key, role)
	h.ready(token, "ses_"+string(role), 1)
	// ownTask is the plan task the claim's work names: its pending task's, else its start's.
	ownTask := func(c supervise.Claim) string {
		if c.Pending != nil && c.Pending.PlanTask != "" {
			return c.Pending.PlanTask
		}
		return c.Start.PlanTask
	}
	if given > 0 || planTask != "" {
		machine, ok := h.supervisor.Machine(token)
		if !ok {
			t.Fatalf("no machine for %s", token)
		}
		const id = "outbox:given"
		if err := machine.Handle(h.ctx, supervise.RequestDeliver{Claim: token, Task: "the given entry's task", ID: id, Generation: 1, Entry: given, PlanTask: planTask}); err != nil {
			t.Fatalf("deliver entry %d of plan task %q to %s: %v", given, planTask, token, err)
		}
		if err := machine.Handle(h.ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: id}); err != nil {
			t.Fatalf("start the turn of entry %d on %s: %v", given, token, err)
		}
		if got := machine.Claim(); got.GivenEntry != given || ownTask(got) != planTask {
			t.Fatalf("the claim %s was given entry %d (pending %+v, start %+v), want entry %d and plan task %q of its own", token, got.GivenEntry, got.Pending, got.Start, given, planTask)
		}
	}
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: key, Parent: &parent, Phase: at, Hold: hold, Generation: 1, Status: "in_progress"})
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	var planTasks []record.PlanTask
	var planSteps []record.PlanStep
	for _, task := range tasks {
		planTasks = append(planTasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".",
			Merges: true, State: record.TaskWaiting})
		for i, step := range task.steps {
			planSteps = append(planSteps, record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: i + 1, Role: step[0],
				Type: plan.BuiltinRoles()[step[0]].Type, Agent: claim.Agent(step[1])})
		}
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, planTasks, planSteps); err != nil {
			return err
		}
		for _, task := range tasks {
			if err := records.MoveTask(ctx, tx, key, 1, task.id, task.place, record.TaskRunning); err != nil {
				return err
			}
			switch task.state {
			case record.TaskHeld:
				if err := records.HoldTask(ctx, tx, key, 1, task.id, ""); err != nil {
					return err
				}
			case record.TaskStopped:
				if err := records.StopTask(ctx, tx, key, 1, task.id, "task "+task.id+" of "+key+" was stopped by its owner"); err != nil {
					return err
				}
			}
		}
		for _, row := range rows {
			row.Issue, row.Role, row.Claim = key, role, token
			if err := records.PutPhase(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	if planTask == "" {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		if got := h.stored(token).State; got != supervise.StateRetired {
			t.Fatalf("the stopped %s is %s, want retired", role, got)
		}
		return h, facts, token
	}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	loc := machine.Claim().Locator
	if loc == nil {
		t.Fatalf("the ready %s runs no process", role)
	}
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptResume(refused, refused, refused)
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone}}); err == nil {
		t.Fatal("the relaunches the runtime refused answered no error")
	}
	if got := machine.Claim(); got.State != supervise.StateFailed || ownTask(got) != planTask {
		t.Fatalf("the %s is %s and its work names plan task %q, want it failed holding plan task %q", role, got.State, ownTask(got), planTask)
	}
	return h, facts, token
}

// A retry of a phase worker's claim is of the step of the claim's own task, which the claim's work
// names (record.ClaimTaskOf: here the entry the claim was given, whose phases row runs that task's
// step), and that task's own standing decides it (record.Issue.TaskWorksAt, record.HeldTasks),
// whatever another task holds the issue in or runs beside it. Every row names agents as
// record.NameAgents does: a's implementer is named for the role, `implementer`, and b's has no
// name, so both run on the role's own claim, whose token ends in the name of a's agent. With a and
// b at their implementer's steps, the claim given b's entry restarts b's step and not a's; with a
// held at its retro beside b's, the claim given b's entry restarts b's retro and leaves a held,
// and the claim given a's entry retries a's hold; with a stopped at its retro beside b's, the claim
// given a's entry restarts a's step, which the workflow refuses with the stop's own answer, and b's
// retro is not restarted; with a held or stopped at a working step, which holds LEGION-209, beside
// b's retro, the claim given b's entry restarts b's retro, whether a's step is the implementer's,
// of the same role, or the reviewer's, of another; the retry of the reviewer's claim of a plan
// of one task held at its reviewer's step is its architect's retry naming no task; and the failed
// claim whose own work names task a (the plan task of the task it still holds), after a moved on to
// its reviewer's step beside b at its implementer's step, restarts naming no task, because a's step
// is no longer of the claim's role: the workflow refuses that restart, as nothing names the claim's
// task of a plan of two.
//
// The faults it catches are the retry read by its role alone (its control: restartWorkedPhase
// reading the role's first held or running step, under which b's claim releases held a of the same
// role), the claim's task read from its agent's name (its control: ownStep reading
// record.Issue.StepOfAgent of the claim's token, the name of a's agent, under which the claim given
// b's entry restarts a's step beside b's, and retries held a beside b's retro), and a restart that
// names the plan task of the claim's work wherever the claim's own step named none (under which
// the failed claim whose work names a restarts a, whose step is the reviewer's).
func TestARetryOfAClaimRestartsTheStepOfItsOwnTask(t *testing.T) {
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	step := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	raised := time.Date(2026, 11, 17, 7, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		hold  *record.Hold
		role  claim.Role
		tasks []ownStepTask
		rows  []record.PhaseRow
		// given is the entry the claim was given (supervise.Claim.GivenEntry), 0 for none, and
		// planTask the plan task its work names, "" for none.
		given    int64
		planTask string
		// retry is whether the fact is the architect's retry of a hold (intake.RetryOrEscalate)
		// rather than a restart of a phase (intake.RestartPhase), and task the task it names.
		retry bool
		task  string
		// refused is whether the route answers the workflow's refusal (409); a is the state task a
		// is left in.
		refused bool
		a       record.TaskState
	}{
		{name: "a and b at their implementer's steps, the claim given b's entry", at: phase.Implementing, role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}}, place: step(1), state: record.TaskRunning},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: step(1), state: record.TaskRunning}},
			rows: []record.PhaseRow{{StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: raised},
				{StepTask: "b", StepPlace: 1, Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "b", a: record.TaskRunning},
		{name: "a held at its retro beside b's, the claim given b's entry", at: phase.Retro, role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}}, place: retro, state: record.TaskHeld},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "a", Entry: 1, EntryRaisedAt: raised}, {StepTask: "b", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "b", a: record.TaskHeld},
		{name: "a held at its retro beside b's, the claim given a's entry", at: phase.Retro, role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}}, place: retro, state: record.TaskHeld},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "b", Entry: 1, EntryRaisedAt: raised}, {StepTask: "a", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, retry: true, task: "a", a: record.TaskRunning},
		{name: "a stopped at its retro beside b's, the claim given a's entry", at: phase.Retro, role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}}, place: retro, state: record.TaskStopped},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "b", Entry: 1, EntryRaisedAt: raised}, {StepTask: "a", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "a", refused: true, a: record.TaskStopped},
		{name: "a held at its implementer's step beside b's retro, the claim given b's entry", at: phase.Held, hold: &record.Hold{From: phase.Implementing},
			role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}, {"reviewer", "reviewer"}}, place: step(1), state: record.TaskHeld},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: raised}, {StepTask: "b", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "b", a: record.TaskHeld},
		{name: "a held at its reviewer's step beside b's retro, the claim given b's entry", at: phase.Held, hold: &record.Hold{From: phase.Reviewing},
			role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}, {"reviewer", "reviewer"}}, place: step(2), state: record.TaskHeld},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: raised}, {StepTask: "b", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "b", a: record.TaskHeld},
		{name: "a stopped at its reviewer's step beside b's retro, the claim given b's entry", at: phase.Held,
			hold: &record.Hold{From: phase.Reviewing, Reason: record.HoldTaskStopped}, role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}, {"reviewer", "reviewer"}}, place: step(2), state: record.TaskStopped},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: retro, state: record.TaskRunning}},
			rows:  []record.PhaseRow{{StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: raised}, {StepTask: "b", Entry: 2, EntryRaisedAt: raised.Add(time.Minute)}},
			given: 2, task: "b", a: record.TaskStopped},
		{name: "a plan of one task held at its reviewer's step", at: phase.Held, hold: &record.Hold{From: phase.Reviewing},
			role: claim.RoleReviewer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}, {"reviewer", "reviewer"}}, place: step(2), state: record.TaskHeld}},
			retry: true, a: record.TaskRunning},
		{name: "a moved on to its reviewer's step beside b at its implementer's, the failed claim whose work names a", at: phase.Implementing,
			role: claim.RoleImplementer,
			tasks: []ownStepTask{
				{id: "a", steps: [][2]string{{"implementer", "implementer"}, {"reviewer", "reviewer"}}, place: step(2), state: record.TaskRunning},
				{id: "b", steps: [][2]string{{"implementer", ""}}, place: step(1), state: record.TaskRunning}},
			planTask: "a", refused: true, a: record.TaskRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, _ := ownStepHarness(t, tc.at, tc.hold, tc.role, tc.tasks, tc.rows, tc.given, tc.planTask)

			recorder := askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", tc.role)
			if refused := recorder.Code == http.StatusConflict; refused != tc.refused || !refused && recorder.Code >= http.StatusMultipleChoices {
				t.Fatalf("the retry of the %s's claim = %d, want refused %t; body %s", tc.role, recorder.Code, tc.refused, recorder.Body)
			}
			var restarts []intake.RestartPhase
			var retries []intake.RetryOrEscalate
			for _, fact := range facts.recorded() {
				switch fact := fact.(type) {
				case intake.RestartPhase:
					restarts = append(restarts, fact)
				case intake.RetryOrEscalate:
					retries = append(retries, fact)
				}
			}
			switch {
			case tc.retry && (len(retries) != 1 || len(restarts) != 0 || retries[0].Task != tc.task):
				t.Fatalf("the retry applied the retries %+v and the restarts %+v, want one retry naming task %q", retries, restarts, tc.task)
			case !tc.retry && (len(restarts) != 1 || len(retries) != 0 || restarts[0].Task != tc.task):
				t.Fatalf("the retry applied the restarts %+v and the retries %+v, want one restart naming task %q", restarts, retries, tc.task)
			}
			if a := taskStates(t, h)["a"]; a.State != tc.a {
				t.Errorf("after the retry task a is %s, want %s", a.State, tc.a)
			}
		})
	}
}

// The owed route's merge-forward term reads the worker of the completing task's own step
// (record.MergeForwardHolds with that task, record.Issue.WorkerOf), whose pull request the ask is
// on: at step, with the implementer's ask open on task b's pull request, the linter of b's step owes
// nothing whether task a's checker step beside it runs, is held or is stopped, and so does a
// checker of b's step beside a's held checker step; once the ask lands, b's linter owes its step;
// and the checker of a plan of one task held by the ask owes nothing.
//
// The fault it catches is the term read on the issue itself: a hold that reaches the first step of
// the phase that takes work, a's checker, under which b's linter is told it owes its step while its
// own pull request's merge forward holds it.
func TestOwedReadsTheMergeForwardOfTheCompletingTasksOwnStep(t *testing.T) {
	const head = "c0de"
	atStep := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	checker := func(held bool) record.RunningStep {
		return record.RunningStep{Task: "a", Place: atStep, Role: "checker", Phase: phase.Step, Agent: "checker", Held: held}
	}
	linter := record.RunningStep{Task: "b", Place: atStep, Role: "linter", Phase: phase.Step, Agent: "linter"}
	otherChecker := record.RunningStep{Task: "b", Place: atStep, Role: "checker", Phase: phase.Step, Agent: "checker-2"}
	for _, tc := range []struct {
		name    string
		running []record.RunningStep
		task    string
		role    claim.Role
		landed  bool
		want    OwedResponse
	}{
		{name: "a runs beside b, another role", running: []record.RunningStep{checker(false), linter}, task: "b", role: "linter"},
		{name: "a held beside b, another role", running: []record.RunningStep{checker(true), linter}, task: "b", role: "linter"},
		{name: "a stopped beside b", running: []record.RunningStep{linter}, task: "b", role: "linter"},
		{name: "a held beside b, the same role", running: []record.RunningStep{checker(true), otherChecker}, task: "b", role: "checker"},
		{name: "a runs beside b, the ask landed", running: []record.RunningStep{checker(false), linter}, task: "b", role: "linter", landed: true,
			want: OwedResponse{Owes: true, Work: "the step phase of LEGION-208"}},
		{name: "a plan of one task", running: []record.RunningStep{checker(false)}, task: "a", role: "checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := &record.MergeForward{Head: head, Base: "main", Phase: phase.Step, Role: claim.RoleImplementer, Why: record.ConflictCheckNotGreen}
			if tc.landed {
				ask.Landed = "d00d"
			}
			task, _ := record.TaskOf(tc.task)
			position := completionPosition{issue: &record.Issue{Key: "LEGION-208", Phase: phase.Step, Running: tc.running, Generation: 1},
				task: task, pullRequest: &record.PullRequest{State: record.PullRequestOpen, Number: 42, HeadSHA: head, Task: tc.task, MergeForward: ask}}
			if got := owedBy(supervise.Claim{Role: tc.role, ServingGeneration: 1}, position, ""); got != tc.want {
				t.Errorf("the %s of task %s with the running steps %+v owes %+v, want %+v", tc.role, tc.task, tc.running, got, tc.want)
			}
		})
	}
}
