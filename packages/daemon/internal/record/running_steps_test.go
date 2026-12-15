package record

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// oneTaskPlan is a plan of issue at generation with one task, a, in state at place, whose steps
// stand for every step phase a task walks: the planner, the implementer, the tester, the reviewer,
// checker (a role the deployment defines, which runs as step) and the owner's acceptance, each
// agent named for its role as NameAgents names a plan's first agents, and none for the owner's
// step, whose agent is the issue's own architect (OwnerClaim).
func oneTaskPlan(issue string, generation uint64, state TaskState, place TaskPlace) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: state, Place: place}}
	var steps []PlanStep
	for i, step := range []PlanStep{
		{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
		{Role: "checker", Type: plan.TypeReview, Agent: "checker"},
		{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	} {
		step.Issue, step.Generation, step.Task, step.Position = issue, generation, "a", i+1
		steps = append(steps, step)
	}
	return v, tasks, steps
}

// putStandingPlan writes the plan with its task where state and place put it, through the moves
// that reach it (putPlanThenMoveTasks): a held task held for the issue's hold's reason, and a
// stopped task stopped by its owner. Placing the task before SeedAt keeps SeedAt on its
// same-standing path, which opens no extra runs.
func putStandingPlan(t *testing.T, tx pgx.Tx, issue Issue, state TaskState, place TaskPlace,
	build func(string, uint64, TaskState, TaskPlace) (PlanVersion, []PlanTask, []PlanStep),
) {
	t.Helper()
	v, tasks, steps := build(issue.Key, issue.Generation, state, place)
	switch state {
	case TaskHeld:
		tasks[0].HoldReason = issue.Hold.Reason
	case TaskStopped:
		tasks[0].StoppedReason = "task a of " + issue.Key + " was stopped by its owner"
	}
	putPlanThenMoveTasks(t, tx, v, tasks, steps)
}

// oneTaskStanding is one row of the guard of an issue of one task: an issue standing in phase,
// held by hold where it is held, its one task in state at place, and the running steps the issue
// reads (want). A held issue's task is held for the hold's reason (TaskHeld), or stopped for a
// stop, so the step a held task stands at reads as held (RunningStep.Held).
type oneTaskStanding struct {
	name  string
	phase phase.Phase
	hold  *Hold
	state TaskState
	place TaskPlace
	want  []RunningStep
}

// oneTaskStandings is one row for each phase of phase.All, and one for each hold an issue of one
// task takes: a failed claim's, an escalation's, the hold for its children before its retro and
// its owner's stop of its task.
func oneTaskStandings() []oneTaskStanding {
	step := func(position int) TaskPlace { return TaskPlace{Kind: PlaceStep, Position: position} }
	retro, merge := TaskPlace{Kind: PlaceRetro}, TaskPlace{Kind: PlaceMerge}
	running := func(place TaskPlace, role claim.Role, at phase.Phase, agent claim.Agent) []RunningStep {
		return []RunningStep{{Task: "a", Place: place, At: place, Role: role, Phase: at, Agent: agent, RunsAsAgent: agent}}
	}
	held := func(steps []RunningStep) []RunningStep {
		steps[0].Held = true
		return steps
	}
	return []oneTaskStanding{
		{name: "admitted", phase: phase.Admitted, state: TaskWaiting},
		{name: "awaiting a person", phase: phase.AwaitingPerson, state: TaskWaiting},
		{name: "awaiting its children", phase: phase.AwaitingChildren, state: TaskRunning, place: step(2)},
		{name: "planning", phase: phase.Planning, state: TaskRunning, place: step(1),
			want: running(step(1), claim.RolePlanner, phase.Planning, "planner")},
		{name: "implementing", phase: phase.Implementing, state: TaskRunning, place: step(2),
			want: running(step(2), claim.RoleImplementer, phase.Implementing, "implementer")},
		{name: "testing", phase: phase.Testing, state: TaskRunning, place: step(3),
			want: running(step(3), claim.RoleTester, phase.Testing, "tester")},
		{name: "reviewing", phase: phase.Reviewing, state: TaskRunning, place: step(4),
			want: running(step(4), claim.RoleReviewer, phase.Reviewing, "reviewer")},
		{name: "a step of the deployment", phase: phase.Step, state: TaskRunning, place: step(5),
			want: running(step(5), "checker", phase.Step, "checker")},
		{name: "accepting", phase: phase.Accepting, state: TaskRunning, place: step(6),
			want: running(step(6), claim.RoleArchitect, phase.Accepting, "")},
		{name: "retro", phase: phase.Retro, state: TaskRunning, place: retro,
			want: running(retro, claim.RoleImplementer, phase.Retro, "implementer")},
		{name: "merging", phase: phase.Merging, state: TaskRunning, place: merge,
			want: running(merge, claim.RoleMerger, phase.Merging, "merger")},
		{name: "verifying", phase: phase.Verifying, state: TaskDone, place: merge},
		{name: "done", phase: phase.Done, state: TaskDone, place: merge},
		{name: "held by a failed claim", phase: phase.Held, hold: &Hold{From: phase.Implementing}, state: TaskHeld, place: step(2),
			want: held(running(step(2), claim.RoleImplementer, phase.Implementing, "implementer"))},
		{name: "held for an escalation", phase: phase.Held, hold: &Hold{From: phase.Step, Reason: HoldEscalated}, state: TaskHeld, place: step(5),
			want: held(running(step(5), "checker", phase.Step, "checker"))},
		{name: "held for its children", phase: phase.Held, hold: &Hold{From: phase.Retro, Reason: HoldForChildren}, state: TaskHeld, place: retro,
			want: held(running(retro, claim.RoleImplementer, phase.Retro, "implementer"))},
		{name: "held for its stopped task", phase: phase.Held, hold: &Hold{From: phase.Testing, Reason: HoldTaskStopped}, state: TaskStopped, place: step(3)},
	}
}

// The guard of every issue of one task: an issue whose plan holds one task, standing in each phase
// of phase.All and in each hold it can take, reads with the issue exactly the step it stands at,
// read from its plan rows: at step the step's role, a role the deployment defines. An issue that
// stands at no step (admitted, awaiting_person, awaiting_children, verifying and done) reads none,
// whatever place its task keeps, and so does one its stopped task holds, whose step is no running
// step. A held issue reads the step its held task keeps. Which of those steps take work is
// workflow.OpenStepsOf's to say, and internal/workflow's
// TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole holds it. Each
// issue is seeded where its task's rows put it (seedAt over the plan the row writes).
//
// The fault it catches is a Running that reads the task's row and not the issue's own standing:
// an issue awaiting its children, whose running task keeps the step its wait holds, then reads
// that step, and its row fails.
func TestAnIssueOfOneTaskReadsTheStepItStandsAtInEveryPhase(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	standings := oneTaskStandings()
	covered := map[phase.Phase]bool{}
	since := planGivenAt.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		for i, standing := range standings {
			covered[standing.phase] = true
			issue := issueFixture(fmt.Sprintf("LEGION-%d", 400+i))
			issue.Hold = standing.hold
			switch standing.phase {
			case phase.AwaitingPerson:
				issue.Awaiting = &Awaiting{Ask: "ask-" + issue.Key, Since: EventMark{Seq: 4}}
			case phase.AwaitingChildren:
				issue.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "Finish the widget.", Reason: "a child of it is open", Since: since}
			}
			putStandingPlan(t, tx, issue, standing.state, standing.place, oneTaskPlan)
			seedAt(t, tx, issue, standing.phase)
		}
	})
	for _, p := range phase.All {
		if !covered[p] {
			t.Fatalf("no row stands in %s, so the guard proves nothing of it", p)
		}
	}

	inTx(t, st, func(tx pgx.Tx) {
		for i, standing := range standings {
			key := fmt.Sprintf("LEGION-%d", 400+i)
			read, err := records.Issue(ctx, tx, key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s (%s) reads back as no record", key, standing.name)
			}
			if !reflect.DeepEqual(read.Running, standing.want) {
				t.Errorf("%s, %s, reads the running steps %+v, want %+v", key, standing.name, read.Running, standing.want)
			}
		}
	})
}

// fiveTasks is a plan of issue at generation with five tasks, each with the steps `implementer
// reviewer` but c, whose steps are `tester reviewer`, and each with its own agents: a running at
// step 1, the implementer's step, whose agent is implementer; b running at step 2, the reviewer's
// step, whose agent is r; c stopped at step 1, the tester's step, a role neither running step
// works, so a read that took c's step for a running one names an agent no running step names; d
// waiting at no act; and e done at its merge.
func fiveTasks(issue string, generation uint64) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	perTask := map[string]struct {
		first     string
		firstType plan.Type
		agents    [2]claim.Agent
	}{
		"a": {"implementer", plan.TypeImplementation, [2]claim.Agent{"implementer", "reviewer"}},
		"b": {"implementer", plan.TypeImplementation, [2]claim.Agent{"implementer-2", "r"}},
		"c": {"tester", plan.TypeTesting, [2]claim.Agent{"tester-3", "reviewer-3"}},
		"d": {"implementer", plan.TypeImplementation, [2]claim.Agent{"implementer-4", "reviewer-4"}},
		"e": {"implementer", plan.TypeImplementation, [2]claim.Agent{"implementer-5", "reviewer-5"}},
	}
	standing := map[string]struct {
		state  TaskState
		place  TaskPlace
		reason string
	}{
		"a": {TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, ""},
		"b": {TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}, ""},
		"c": {TaskStopped, TaskPlace{Kind: PlaceStep, Position: 1}, "task c of " + issue + " was stopped by its owner"},
		"d": {TaskWaiting, TaskPlace{}, ""},
		"e": {TaskDone, TaskPlace{Kind: PlaceMerge}, ""},
	}
	var tasks []PlanTask
	var steps []PlanStep
	for _, task := range []string{"a", "b", "c", "d", "e"} {
		tasks = append(tasks, PlanTask{Issue: issue, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: standing[task].state, Place: standing[task].place, StoppedReason: standing[task].reason})
		own := perTask[task]
		steps = append(steps,
			PlanStep{Issue: issue, Generation: generation, Task: task, Position: 1, Role: own.first, Type: own.firstType, Agent: own.agents[0]},
			PlanStep{Issue: issue, Generation: generation, Task: task, Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: own.agents[1]})
	}
	return v, tasks, steps
}

// An issue reads each of its running steps with the issue, from its plan rows: of five tasks, a at
// the implementer's step, b at the reviewer's, c stopped, d waiting and e done, the issue reads a
// and b in task id order, with the role, the phase and the agent of each, through Issue, Issues,
// LiveIssues, SlottedIssues and TreeIssues alike. An issue held from implementing, its two running
// tasks held for its hold's reason, reads the same two steps, each marked held as its task is.
// RunningAt(implementing) holds a alone. Each step names two agents (PlaceAgents): the plan's name
// of its agent (Agent) and the agent of the claim it runs on (RunsAsAgent), which is the step's
// stored name: b's are r and r. So the running step whose plan agent is "r" is b, and "reviewer",
// the role of b's step and no plan's name of a running step's agent, names none, nor does
// "tester": the stopped task c stands at the tester's step, and a stopped task's step is no
// running step. The run of r's claim, which b's run starts on, is b's (RunOfClaim), the reviewer's
// own claim runs none, and the agent of the stopped task c runs no step, so its claim has no run.
// An issue on the default plan of today's line (seedAt) holds one
// step of the task default, at the place of its phase on that line, with the role of that phase,
// and none while it stands at admitted, where it has no plan rows.
//
// The fault it catches is a reader that sees one running step of several (its control: the read
// that keeps the first running step alone).
func TestAnIssueReadsEachOfItsRunningSteps(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	planned := issueFixture("LEGION-208")
	held := issueFixture("LEGION-209")
	held.Phase, held.Hold = phase.Held, &Hold{From: phase.Implementing, Reason: HoldEscalated}
	bare := issueFixture("LEGION-210")
	admitted := issueFixture("LEGION-211")
	admitted.Phase = phase.Admitted
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{planned, held} {
			v, tasks, steps := fiveTasks(issue.Key, issue.Generation)
			putPlanThenMoveTasks(t, tx, v, tasks, steps)
		}
		for _, task := range []string{"a", "b"} {
			must(t, records.HoldTask(ctx, tx, taskOf(t, tx, held.Key, held.Generation, task).ID, held.Hold.Reason))
		}
		for i, issue := range []Issue{planned, held, bare, admitted} {
			seedAt(t, tx, issue, issue.Phase)
			must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: i, AdmittedAt: planGivenAt}))
		}
	})

	step1, step2 := TaskPlace{Kind: PlaceStep, Position: 1}, TaskPlace{Kind: PlaceStep, Position: 2}
	a := RunningStep{Task: "a", Place: step1, At: step1, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer"}
	b := RunningStep{Task: "b", Place: step2, At: step2, Role: claim.RoleReviewer, Phase: phase.Reviewing, Agent: "r", RunsAsAgent: "r"}
	heldA, heldB := a, b
	heldA.Held, heldB.Held = true, true
	want := map[string][]RunningStep{
		planned.Key:  {a, b},
		held.Key:     {heldA, heldB},
		bare.Key:     {{Task: plan.DefaultTask, Place: step2, At: step2, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer"}},
		admitted.Key: nil,
	}
	inTx(t, st, func(tx pgx.Tx) {
		reads := map[string]func() ([]Issue, error){
			"Issues":        func() ([]Issue, error) { return records.Issues(ctx, tx) },
			"LiveIssues":    func() ([]Issue, error) { return records.LiveIssues(ctx, tx, planned.Project) },
			"SlottedIssues": func() ([]Issue, error) { return records.SlottedIssues(ctx, tx, planned.Project) },
			"Issue": func() ([]Issue, error) {
				var issues []Issue
				for key := range want {
					issue, err := records.Issue(ctx, tx, key)
					if err != nil || issue == nil {
						return nil, err
					}
					issues = append(issues, *issue)
				}
				return issues, nil
			},
			"TreeIssues": func() ([]Issue, error) {
				var issues []Issue
				for key := range want {
					tree, err := records.TreeIssues(ctx, tx, key)
					if err != nil {
						return nil, err
					}
					issues = append(issues, tree...)
				}
				return issues, nil
			},
		}
		for name, read := range reads {
			issues, err := read()
			must(t, err)
			seen := map[string]bool{}
			for _, issue := range issues {
				if wanted, ok := want[issue.Key]; ok {
					seen[issue.Key] = true
					if !reflect.DeepEqual(issue.Running, wanted) {
						t.Errorf("%s reads %s with the running steps %+v, want %+v", name, issue.Key, issue.Running, wanted)
					}
				}
			}
			if len(seen) != len(want) {
				t.Errorf("%s read %d of the %d issues, so it proves nothing of the others: %v", name, len(seen), len(want), seen)
			}
		}

		read, err := records.Issue(ctx, tx, planned.Key)
		must(t, err)
		if got := read.RunningAt(phase.Implementing); !reflect.DeepEqual(got, []RunningStep{a}) {
			t.Errorf("RunningAt(implementing) of %s = %+v, want a alone: %+v", planned.Key, got, a)
		}
		// A fact of an agent names its claim, and its task is the task of that claim's run. Each
		// step's run starts on the claim the step runs as (RunsAsAgent), so b's run is r's claim's;
		// the reviewer's own claim, the role of b's step, runs no run (RunOfClaim reads the run's
		// stored claim alone); and tester-3, the agent of the stopped task c, runs none.
		token := func(agent claim.Agent) claim.Token {
			t.Helper()
			got, err := claim.AgentToken("legion", planned.Key, agent)
			must(t, err)
			return got
		}
		at := planGivenAt
		for _, step := range []RunningStep{a, b} {
			worker, place := token(step.RunsAsAgent), step.Place.StepPlace(step.Task)
			_, err := records.StartRun(ctx, tx, taskOf(t, tx, planned.Key, planned.Generation, step.Task).ID, step.Place, RunStart{Claim: worker, StartedAt: at,
				Record: func(StepRef) StepRecord {
					return StepRecord{Task: place.Task, Step: place.Place, Kind: place.Kind, Agent: string(worker), Generation: planned.Generation, StartedAt: &at}
				}})
			must(t, err)
		}
		if run, ran, err := records.RunOfClaim(ctx, tx, planned.Key, planned.Generation, token("r")); err != nil || !ran ||
			run.Ref.Task().String() != "b" || run.Ref.Place() != b.Place.StepPlace("b") || run.Role != claim.RoleReviewer {
			t.Errorf("the run of r's claim on %s = %+v of %q, %t, %v; want b's run of the reviewer's step", planned.Key, run.Ref, run.Role, ran, err)
		}
		if run, ran, err := records.RunOfClaim(ctx, tx, planned.Key, planned.Generation, token("reviewer")); err != nil || ran {
			t.Errorf("the run of the reviewer's claim on %s = %+v, %t, %v; want none: b's run is on r's claim, the step's stored name", planned.Key, run.Ref, ran, err)
		}
		if run, ran, err := records.RunOfClaim(ctx, tx, planned.Key, planned.Generation, token("tester-3")); err != nil || ran {
			t.Errorf("the run of tester-3's claim on %s = %+v, %v; want none: its task c is stopped, and runs no step", planned.Key, run.Ref, err)
		}
		planAgent := func(agent claim.Agent) (RunningStep, bool) {
			at := slices.IndexFunc(read.Running, func(step RunningStep) bool { return step.Agent == agent })
			if at < 0 {
				return RunningStep{}, false
			}
			return read.Running[at], true
		}
		if got, ok := planAgent("r"); !ok || got != b {
			t.Errorf("the running step of plan agent r of %s = %+v (%t), want b's step %+v: r is the plan's name of b's agent", planned.Key, got, ok, b)
		}
		if got, ok := planAgent("reviewer"); ok {
			t.Errorf("the running step of plan agent reviewer of %s = %+v, want none: reviewer names b's claim, and no running step's agent in the plan", planned.Key, got)
		}
		if got, ok := planAgent("tester"); ok {
			t.Errorf("the running step of plan agent tester of %s = %+v, want none: task c is stopped at the tester's step, and a stopped task's step is no running step", planned.Key, got)
		}
		if got, ok := planAgent(""); ok {
			t.Errorf("the running step of plan agent \"\" of %s = %+v, want none: no running step's agent is named \"\"", planned.Key, got)
		}
		// The read of the running steps alone, which a move of a task reads again, answers what
		// the issue's own read answers.
		for _, key := range []string{planned.Key, held.Key, bare.Key} {
			issue, err := records.Issue(ctx, tx, key)
			must(t, err)
			alone, err := records.RunningSteps(ctx, tx, *issue, PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
			must(t, err)
			if !reflect.DeepEqual(alone, issue.Running) {
				t.Errorf("RunningSteps of %s = %+v, want the issue's own read %+v", key, alone, issue.Running)
			}
		}
	})
}

// The step a stop ended is no running step, and is read from the plan rows while the issue's stop
// holds it (StoppedStep): the role, the phase and the agent of the step the stopped task stands
// at, here checker's step 5, a role the deployment defines, whose role the phase step does not name,
// read for the stopped task by its id and for the issue that names no task alike. An issue held
// for an escalation with its task held has none, and so does an issue that is not held, and an
// issue whose task was stopped before its first step.
//
// The fault it catches is the step read from the issue's phase rather than its plan rows (its
// control), which names no role at step.
func TestTheStepAStopEndedIsReadFromThePlanRows(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	stopped := issueFixture("LEGION-208")
	stopped.Phase, stopped.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldTaskStopped}
	escalated := issueFixture("LEGION-209")
	escalated.Phase, escalated.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldEscalated}
	working := issueFixture("LEGION-210")
	working.Phase = phase.Step
	early := issueFixture("LEGION-211")
	early.Phase, early.Hold = phase.Held, &Hold{From: phase.Admitted, Reason: HoldTaskStopped}
	atChecker := TaskPlace{Kind: PlaceStep, Position: 5}
	inTx(t, st, func(tx pgx.Tx) {
		for _, standing := range []struct {
			issue Issue
			state TaskState
			place TaskPlace
		}{
			{stopped, TaskStopped, atChecker},
			{escalated, TaskHeld, atChecker},
			{working, TaskRunning, atChecker},
			{early, TaskStopped, TaskPlace{}},
		} {
			putStandingPlan(t, tx, standing.issue, standing.state, standing.place, oneTaskPlan)
			seedAt(t, tx, standing.issue, standing.issue.Phase)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.Issue(ctx, tx, stopped.Key)
		must(t, err)
		if len(read.Running) != 0 {
			t.Errorf("%s, its task stopped, reads the running steps %+v, want none", stopped.Key, read.Running)
		}
		want := RunningStep{Task: "a", Place: atChecker, At: atChecker, Role: "checker", Phase: phase.Step, Agent: "checker", RunsAsAgent: "checker"}
		for _, task := range []string{"", "a"} {
			step, ok, err := records.StoppedStep(ctx, tx, *read, task)
			must(t, err)
			if !ok || step != want {
				t.Errorf("StoppedStep of %s for task %q = %+v (%t), want %+v", stopped.Key, task, step, ok, want)
			}
		}
		for _, key := range []string{escalated.Key, working.Key, early.Key} {
			other, err := records.Issue(ctx, tx, key)
			must(t, err)
			for _, task := range []string{"", "a"} {
				if step, ok, err := records.StoppedStep(ctx, tx, *other, task); err != nil || ok {
					t.Errorf("StoppedStep of %s for task %q = %+v (%t, %v), want none: no stop of its task ended a step", key, task, step, ok, err)
				}
			}
		}
	})
}

// builtTask is a plan of issue at generation with one task, a, on `implementer reviewer`, in state
// at place, whose implementer's step is the agent builder's: a name no role has, so the agent of
// the task's retro is told from the implementer's own name and from the merger's.
func builtTask(issue string, generation uint64, state TaskState, place TaskPlace) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: state, Place: place}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "builder"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
	}
	return v, tasks, steps
}

// A parent held for its children stands at its retro on every line (StandsAt), and reads its
// running step there: held from merging, its task held at its merge, it reads the step of its
// retro, the retro's place, the phase retro, the implementer and the agent of the task's last step
// of the type implementation, exactly as a parent held from retro with its task held at its retro
// reads it. The issue's own read and the read of the steps alone (RunningSteps) agree on each. A
// held issue's task is held for the hold's reason (TaskHeld), so the step it reads is marked held.
//
// Every other issue whose task stands at its merge reads the merger's step there, whose agent is
// the merger's own and not the plan step its row carries: one in merging, one held from merging
// by a failed claim or for an escalation, a read of a held issue's pod, which holds no hold reason
// (IssueStanding), and the step a stop ended (StoppedStep).
//
// The faults it catches are a read of the held parent's steps at the place its task keeps (its
// control: RunningOf with no reading of the hold), which names the merger at its merge, and a
// merge row read with the agent of the plan step it carries, which names builder the merge's
// agent.
func TestAParentHeldForItsChildrenReadsTheStepAtItsMergeAsItsRetros(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	retro, merge := TaskPlace{Kind: PlaceRetro}, TaskPlace{Kind: PlaceMerge}
	// The retro runs on the claim of the stored name of the task's last implementation step,
	// builder, as every planned step runs on its stored name (PlaceAgents).
	atRetro := []RunningStep{{Task: "a", Place: retro, At: retro, Role: claim.RoleImplementer, Phase: phase.Retro, Agent: "builder", RunsAsAgent: "builder", Held: true}}
	atMerge := []RunningStep{{Task: "a", Place: merge, At: merge, Role: claim.RoleMerger, Phase: phase.Merging, Agent: "merger", RunsAsAgent: "merger"}}
	heldAtMerge := []RunningStep{{Task: "a", Place: merge, At: merge, Role: claim.RoleMerger, Phase: phase.Merging, Agent: "merger", RunsAsAgent: "merger", Held: true}}
	standings := []struct {
		name  string
		phase phase.Phase
		hold  *Hold
		state TaskState
		place TaskPlace
		want  []RunningStep
	}{
		{name: "held from merging for its children", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldForChildren},
			state: TaskHeld, place: merge, want: atRetro},
		{name: "held from retro for its children", phase: phase.Held, hold: &Hold{From: phase.Retro, Reason: HoldForChildren},
			state: TaskHeld, place: retro, want: atRetro},
		{name: "merging", phase: phase.Merging, state: TaskRunning, place: merge, want: atMerge},
		{name: "held from merging by a failed claim", phase: phase.Held, hold: &Hold{From: phase.Merging},
			state: TaskHeld, place: merge, want: heldAtMerge},
		{name: "held from merging for an escalation", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldEscalated},
			state: TaskHeld, place: merge, want: heldAtMerge},
		{name: "held from merging for its stopped task", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldTaskStopped},
			state: TaskStopped, place: merge},
	}
	key := func(i int) string { return fmt.Sprintf("LEGION-%d", 500+i) }
	inTx(t, st, func(tx pgx.Tx) {
		for i, standing := range standings {
			issue := issueFixture(key(i))
			issue.Hold = standing.hold
			putStandingPlan(t, tx, issue, standing.state, standing.place, builtTask)
			seedAt(t, tx, issue, standing.phase)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for i, standing := range standings {
			read, err := records.Issue(ctx, tx, key(i))
			must(t, err)
			if read == nil {
				t.Fatalf("%s (%s) reads back as no record", key(i), standing.name)
			}
			if !reflect.DeepEqual(read.Running, standing.want) {
				t.Errorf("%s, %s, reads the running steps %+v, want %+v", read.Key, standing.name, read.Running, standing.want)
			}
			alone, err := records.RunningSteps(ctx, tx, *read, PhaseCopy{Phase: read.Phase, Hold: read.Hold})
			must(t, err)
			if !reflect.DeepEqual(alone, read.Running) {
				t.Errorf("RunningSteps of %s, %s, = %+v, want the issue's own read %+v", read.Key, standing.name, alone, read.Running)
			}
		}

		held, err := records.Issue(ctx, tx, key(0))
		must(t, err)
		rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", *held)
		must(t, err)
		if want := []pods.RunningRow{{Task: "a", Held: true, Kind: PlaceMerge, Role: "implementer", Agent: "builder", At: 1}}; !planned || !reflect.DeepEqual(rows, want) {
			t.Fatalf("the plan rows of %s read as %+v (planned %t), want its merge row with the step that runs its retro: %+v", held.Key, rows, planned, want)
		}
		pod := IssueStanding(held.Key, pods.StepStanding{Phase: held.Phase, HeldFrom: held.Hold.From, Planned: planned, Running: rows})
		if !reflect.DeepEqual(pod.Running, heldAtMerge) {
			t.Errorf("a read of the pod of %s, which holds no hold reason, reads the running steps %+v, want the merger's at its merge %+v",
				held.Key, pod.Running, heldAtMerge)
		}

		stopped, err := records.Issue(ctx, tx, key(5))
		must(t, err)
		if step, ok, err := records.StoppedStep(ctx, tx, *stopped, ""); err != nil || !ok || step != atMerge[0] {
			t.Errorf("StoppedStep of %s = %+v (%t, %v), want the merger's step at its merge %+v", stopped.Key, step, ok, err, atMerge[0])
		}
	})
}
