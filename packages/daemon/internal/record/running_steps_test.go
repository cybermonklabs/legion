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

// oneTaskStanding is one row of the guard of an issue of one task: an issue standing in phase,
// held by hold where it is held, its one task in state at place, and the running steps the issue
// reads (want). Whether a step is held is the issue's hold, which the row sets.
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
		return []RunningStep{{Task: "a", Place: place, Role: role, Phase: at, Agent: agent, RunsAsAgent: agent}}
	}
	return []oneTaskStanding{
		{name: "admitted", phase: phase.Admitted, state: TaskWaiting},
		{name: "awaiting a person", phase: phase.AwaitingPerson, state: TaskRunning, place: step(1)},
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
		{name: "verifying", phase: phase.Verifying, state: TaskRunning, place: merge},
		{name: "done", phase: phase.Done, state: TaskDone, place: merge},
		{name: "held by a failed claim", phase: phase.Held, hold: &Hold{From: phase.Implementing}, state: TaskRunning, place: step(2),
			want: running(step(2), claim.RoleImplementer, phase.Implementing, "implementer")},
		{name: "held for an escalation", phase: phase.Held, hold: &Hold{From: phase.Step, Reason: HoldEscalated}, state: TaskRunning, place: step(5),
			want: running(step(5), "checker", phase.Step, "checker")},
		{name: "held for its children", phase: phase.Held, hold: &Hold{From: phase.Retro, Reason: HoldForChildren}, state: TaskRunning, place: retro,
			want: running(retro, claim.RoleImplementer, phase.Retro, "implementer")},
		{name: "held for its stopped task", phase: phase.Held, hold: &Hold{From: phase.Testing, Reason: HoldTaskStopped}, state: TaskStopped, place: step(3)},
	}
}

// The guard of every issue of one task: an issue whose plan holds one task, standing in each phase
// of phase.All and in each hold it can take, reads with the issue exactly the step it stands at,
// read from its plan rows: at step the step's role, a role the deployment defines. An issue that
// stands at no step (admitted, awaiting_person, awaiting_children, verifying and done) reads none,
// whatever place its task keeps, and so does one its stopped task holds, whose step is no running
// step. A held issue reads the step its hold keeps. Which of those steps take work is
// workflow.OpenStepsOf's to say, and internal/workflow's
// TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole holds it.
//
// The fault it catches is a Running that reads the task's row and not the issue's own standing:
// an issue awaiting a person or its children, or one in verifying whose task keeps its merge, then
// reads the step its task keeps, and those rows fail.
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
			issue.Phase, issue.Hold = standing.phase, standing.hold
			switch standing.phase {
			case phase.AwaitingPerson:
				issue.Awaiting = &Awaiting{Ask: "ask-" + issue.Key, Since: EventMark{Seq: 4}}
			case phase.AwaitingChildren:
				issue.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "Finish the widget.", Reason: "a child of it is open", Since: since}
			}
			must(t, records.PutIssue(ctx, tx, issue))
			v, tasks, steps := oneTaskPlan(issue.Key, issue.Generation, standing.state, standing.place)
			putPlan(t, tx, v, tasks, steps)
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
		state TaskState
		place TaskPlace
	}{
		"a": {TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}},
		"b": {TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}},
		"c": {TaskStopped, TaskPlace{Kind: PlaceStep, Position: 1}},
		"d": {TaskWaiting, TaskPlace{}},
		"e": {TaskDone, TaskPlace{Kind: PlaceMerge}},
	}
	var tasks []PlanTask
	var steps []PlanStep
	for _, task := range []string{"a", "b", "c", "d", "e"} {
		tasks = append(tasks, PlanTask{Issue: issue, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: standing[task].state, Place: standing[task].place})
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
// LiveIssues, SlottedIssues and TreeIssues alike. An issue held from implementing reads the same
// two steps, which its hold holds, as it holds each step the issue runs. RunningAt(implementing)
// holds a alone. Each step has a plan identity (Agent) and a claim identity (RunsAsAgent).
// This plan holds several tasks, so b's two names are r: both the plan lookup and
// StepOfClaimAgent("r") find b, while neither finds reviewer. The stopped tester's step is absent.
// A run with no plan rows reads the default task's step at its phase, and none at admitted.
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
		for i, issue := range []Issue{planned, held, bare, admitted} {
			must(t, records.PutIssue(ctx, tx, issue))
			must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: i, AdmittedAt: planGivenAt}))
		}
		for _, issue := range []Issue{planned, held} {
			v, tasks, steps := fiveTasks(issue.Key, issue.Generation)
			putPlan(t, tx, v, tasks, steps)
		}
	})

	step1, step2 := TaskPlace{Kind: PlaceStep, Position: 1}, TaskPlace{Kind: PlaceStep, Position: 2}
	a := RunningStep{Task: "a", Place: step1, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer"}
	b := RunningStep{Task: "b", Place: step2, Role: claim.RoleReviewer, Phase: phase.Reviewing, Agent: "r", RunsAsAgent: "r"}
	want := map[string][]RunningStep{
		planned.Key:  {a, b},
		held.Key:     {a, b},
		bare.Key:     {{Task: plan.DefaultTask, Place: step2, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer", noPlanRows: true}},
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
		planAgent := func(agent claim.Agent) (RunningStep, bool) {
			at := slices.IndexFunc(read.Running, func(step RunningStep) bool { return step.Agent == agent })
			if at < 0 {
				return RunningStep{}, false
			}
			return read.Running[at], true
		}
		if got, ok := planAgent("r"); !ok || got != b {
			t.Errorf("the running step of plan agent r of %s = %+v (%t), want b's step %+v", planned.Key, got, ok, b)
		}
		for _, agent := range []claim.Agent{"reviewer", "tester", ""} {
			if got, ok := planAgent(agent); ok {
				t.Errorf("the running step of plan agent %q of %s = %+v, want none", agent, planned.Key, got)
			}
		}
		if got, ok := read.StepOfClaimAgent("r"); !ok || got != b {
			t.Errorf("StepOfClaimAgent(r) of %s = %+v (%t), want b's step %+v: b runs on r's claim", planned.Key, got, ok, b)
		}
		for _, agent := range []claim.Agent{"reviewer", "tester", "tester-3", ""} {
			if got, ok := read.StepOfClaimAgent(agent); ok {
				t.Errorf("StepOfClaimAgent(%q) of %s = %+v, want none: no running step uses that claim", agent, planned.Key, got)
			}
		}
		// The read of the running steps alone, which a move of a task reads again, answers what
		// the issue's own read answers.
		for _, key := range []string{planned.Key, held.Key, bare.Key} {
			issue, err := records.Issue(ctx, tx, key)
			must(t, err)
			alone, err := records.RunningSteps(ctx, tx, *issue)
			must(t, err)
			if !reflect.DeepEqual(alone, issue.Running) {
				t.Errorf("RunningSteps of %s = %+v, want the issue's own read %+v", key, alone, issue.Running)
			}
		}
	})
}

// The step a stop ended is no running step, and is read from the plan rows while the issue's stop
// holds it (StoppedStep): the role, the phase and the agent of the step the stopped task stands
// at, here checker's step 5, a role the deployment defines, whose role the phase step does not name.
// An issue held for an escalation with its task running has none, and so does an issue that is not
// held, and an issue whose task was stopped before its first step.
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
			{escalated, TaskRunning, atChecker},
			{working, TaskRunning, atChecker},
			{early, TaskStopped, TaskPlace{}},
		} {
			must(t, records.PutIssue(ctx, tx, standing.issue))
			v, tasks, steps := oneTaskPlan(standing.issue.Key, standing.issue.Generation, standing.state, standing.place)
			putPlan(t, tx, v, tasks, steps)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.Issue(ctx, tx, stopped.Key)
		must(t, err)
		if len(read.Running) != 0 {
			t.Errorf("%s, its task stopped, reads the running steps %+v, want none", stopped.Key, read.Running)
		}
		step, ok, err := records.StoppedStep(ctx, tx, *read)
		must(t, err)
		if want := (RunningStep{Task: "a", Place: atChecker, Role: "checker", Phase: phase.Step, Agent: "checker", RunsAsAgent: "checker"}); !ok || step != want {
			t.Errorf("StoppedStep of %s = %+v (%t), want %+v", stopped.Key, step, ok, want)
		}
		for _, key := range []string{escalated.Key, working.Key, early.Key} {
			other, err := records.Issue(ctx, tx, key)
			must(t, err)
			if step, ok, err := records.StoppedStep(ctx, tx, *other); err != nil || ok {
				t.Errorf("StoppedStep of %s = %+v (%t, %v), want none: no stop of its task ended a step", key, step, ok, err)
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
// running step there: held from merging, its task at its merge, it reads the step of its retro,
// the retro's place, the phase retro, the implementer and the agent of the task's last step of the
// type implementation, exactly as a parent held from retro with its task at its retro reads it.
// With no plan rows it reads the task default's step at the retro of today's line. The issue's own
// read and the read of the steps alone (RunningSteps) agree on each.
//
// Every other issue whose task stands at its merge reads the merger's step there, whose agent is
// the merger's own and not the plan step its row carries: one in merging, one held from merging
// by a failed claim or for an escalation, with plan rows or with none, a read of a held issue's
// pod, which holds no hold reason (IssueStanding), and the step a stop ended (StoppedStep).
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
	atRetro := []RunningStep{{Task: "a", Place: retro, Role: claim.RoleImplementer, Phase: phase.Retro, Agent: "builder", RunsAsAgent: "builder"}}
	atMerge := []RunningStep{{Task: "a", Place: merge, Role: claim.RoleMerger, Phase: phase.Merging, Agent: "merger", RunsAsAgent: "merger"}}
	standings := []struct {
		name    string
		phase   phase.Phase
		hold    *Hold
		planned bool
		state   TaskState
		place   TaskPlace
		want    []RunningStep
	}{
		{name: "held from merging for its children", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldForChildren},
			planned: true, state: TaskRunning, place: merge, want: atRetro},
		{name: "held from retro for its children", phase: phase.Held, hold: &Hold{From: phase.Retro, Reason: HoldForChildren},
			planned: true, state: TaskRunning, place: retro, want: atRetro},
		{name: "merging", phase: phase.Merging, planned: true, state: TaskRunning, place: merge, want: atMerge},
		{name: "held from merging by a failed claim", phase: phase.Held, hold: &Hold{From: phase.Merging},
			planned: true, state: TaskRunning, place: merge, want: atMerge},
		{name: "held from merging for an escalation", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldEscalated},
			planned: true, state: TaskRunning, place: merge, want: atMerge},
		{name: "held from merging for its stopped task", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldTaskStopped},
			planned: true, state: TaskStopped, place: merge},
		{name: "held from merging for its children, with no plan rows", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldForChildren},
			want: []RunningStep{{Task: plan.DefaultTask, Place: retro, Role: claim.RoleImplementer, Phase: phase.Retro, Agent: "implementer", RunsAsAgent: "implementer", noPlanRows: true}}},
		{name: "held from merging for an escalation, with no plan rows", phase: phase.Held, hold: &Hold{From: phase.Merging, Reason: HoldEscalated},
			want: []RunningStep{{Task: plan.DefaultTask, Place: merge, Role: claim.RoleMerger, Phase: phase.Merging, Agent: "merger", RunsAsAgent: "merger", noPlanRows: true}}},
	}
	key := func(i int) string { return fmt.Sprintf("LEGION-%d", 500+i) }
	inTx(t, st, func(tx pgx.Tx) {
		for i, standing := range standings {
			issue := issueFixture(key(i))
			issue.Phase, issue.Hold = standing.phase, standing.hold
			must(t, records.PutIssue(ctx, tx, issue))
			if standing.planned {
				v, tasks, steps := builtTask(issue.Key, issue.Generation, standing.state, standing.place)
				putPlan(t, tx, v, tasks, steps)
			}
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
			alone, err := records.RunningSteps(ctx, tx, *read)
			must(t, err)
			if !reflect.DeepEqual(alone, read.Running) {
				t.Errorf("RunningSteps of %s, %s, = %+v, want the issue's own read %+v", read.Key, standing.name, alone, read.Running)
			}
		}

		held, err := records.Issue(ctx, tx, key(0))
		must(t, err)
		rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", *held)
		must(t, err)
		if want := []pods.RunningRow{{Task: "a", Kind: PlaceMerge, Role: "implementer", Agent: "builder", At: 1}}; !planned || !reflect.DeepEqual(rows, want) {
			t.Fatalf("the plan rows of %s read as %+v (planned %t), want its merge row with the step that runs its retro: %+v", held.Key, rows, planned, want)
		}
		pod := IssueStanding(held.Key, pods.StepStanding{Phase: held.Phase, HeldFrom: held.Hold.From, Planned: planned, Running: rows})
		if !reflect.DeepEqual(pod.Running, atMerge) {
			t.Errorf("a read of the pod of %s, which holds no hold reason, reads the running steps %+v, want the merger's at its merge %+v",
				held.Key, pod.Running, atMerge)
		}

		stopped, err := records.Issue(ctx, tx, key(5))
		must(t, err)
		if step, ok, err := records.StoppedStep(ctx, tx, *stopped); err != nil || !ok || step != atMerge[0] {
			t.Errorf("StoppedStep of %s = %+v (%t, %v), want the merger's step at its merge %+v", stopped.Key, step, ok, err, atMerge[0])
		}
	})
}

// A running step's claim is found by the name of the claim that runs it (RunsAsAgent), not by its
// plan name (Agent): a keyed step of another role runs on its stored name's claim in a plan of one
// task as in a plan of several, and a step whose row stores no name runs on its role's own claim
// while its plan name is none. Control: StepOfClaimAgent comparing Agent instead of RunsAsAgent
// fails the unnamed row; the rule a plan of one task read before, which ran a keyed step of another
// role on that role's own claim, fails the keyed rows in one task.
func TestAClaimLookupUsesTheRunningStepsClaimNameNotItsPlanName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		byTask            bool
		key               string
		agent, claimAgent claim.Agent
	}{
		{"a keyed step of another role, in one task", false, "k", "implementer", "implementer"},
		{"a keyed step of another role, in several tasks", true, "k", "implementer", "implementer"},
		{"a step whose row stores no name", false, "", "", "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := Issue{Key: "LEGION-208", Phase: phase.Testing}
			issue.Running = RunningOf(issue, true, []pods.RunningRow{{
				Task: "a", Kind: PlaceStep, Position: 2, Role: "tester", Key: tc.key, Agent: string(tc.agent), At: 2, ByTask: tc.byTask,
			}})
			if len(issue.Running) != 1 {
				t.Fatalf("RunningOf = %+v, want one step", issue.Running)
			}
			step := issue.Running[0]
			if step.Agent != tc.agent || step.RunsAsAgent != tc.claimAgent {
				t.Fatalf("the running step = %+v, want plan name %q and claim name %s", step, tc.agent, tc.claimAgent)
			}
			for _, agent := range []claim.Agent{"implementer", "tester", ""} {
				got, found := issue.StepOfClaimAgent(agent)
				if want := agent == tc.claimAgent; found != want || found && got != step {
					t.Errorf("StepOfClaimAgent(%q) = %+v (%t), want found %t", agent, got, found, want)
				}
			}
		})
	}
}
