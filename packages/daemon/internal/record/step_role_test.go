package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// checkerPlan is the plan `implementer checker` of issue at generation, its one task a in state at
// place: the implementer at step 1, then checker, a role of the deployment, at step 2.
func checkerPlan(issue string, generation uint64, state TaskState, place TaskPlace) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: state, Place: place}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "checker", Type: "review"},
	}
	return v, tasks, steps
}

// stepRun starts the run of the step at place of task of issue at generation, by the claim of
// agent, as the delivered start of that step opens it, and answers it: the run the issue's step
// role is read from (stepRoleSQL).
func stepRun(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string, place TaskPlace, agent claim.Agent) Run {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, agent)
	must(t, err)
	run, err := startTestRun(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID,
		place, token, string(agent), RunEntry{}, planGivenAt)
	must(t, err)
	return run
}

// An issue reads the running step its task stands at, from its plan rows, with the issue: the
// plan `implementer checker` at its second step reads checker at step through Issue, Issues,
// LiveIssues, SlottedIssues and TreeIssues alike, and RunningAt(step) answers it. An issue held from
// that step, its task held, reads it too, held, so RunningAt of the phase its hold left answers
// checker while RunningAt(held) answers none. An issue on the default plan of today's line reads
// none at step, and so does one whose rows of that plan are of another generation. An issue at step
// keeps its slot and is at work.
//
// Each write of an issue's standing (PutStanding) records in issues.observed_step_role the role of
// the step it stands at, read from its step-run rows as the write finds them (stepRoleSQL):
// the issue at step and the one held from it, whose held task's run stays open, record checker, the
// role of that open run; the one held from it for its stopped task (HoldTaskStopped, its task
// TaskStopped) records checker too, the role of the run its stop ended; and the two issues on
// today's line record none. Dispatch publishes that column as the role of the step an issue runs or
// is held from, so a stopped task, which is no running step, still gives its issue's step role.
func TestAnIssueReadsTheRoleOfItsRunningStep(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	running := issueFixture("LEGION-208")
	running.Phase = phase.Step
	held := issueFixture("LEGION-209")
	held.Phase, held.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldEscalated}
	bare := issueFixture("LEGION-210")
	earlier := issueFixture("LEGION-211")
	stopped := issueFixture("LEGION-213")
	stopped.Phase, stopped.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldTaskStopped}
	issues := []Issue{running, held, bare, earlier, stopped}
	inTx(t, st, func(tx pgx.Tx) {
		atStep := TaskPlace{Kind: PlaceStep, Position: 2}
		v, tasks, steps := checkerPlan(running.Key, running.Generation, TaskRunning, atStep)
		putPlanThenMoveTasks(t, tx, v, tasks, steps)
		stepRun(t, tx, running.Key, running.Generation, "a", atStep, "checker")
		v, tasks, steps = checkerPlan(held.Key, held.Generation, TaskRunning, atStep)
		putPlanThenMoveTasks(t, tx, v, tasks, steps)
		stepRun(t, tx, held.Key, held.Generation, "a", atStep, "checker")
		must(t, records.HoldTask(ctx, tx, taskOf(t, tx, held.Key, held.Generation, "a").ID, held.Hold.Reason))
		v, tasks, steps = checkerPlan(earlier.Key, earlier.Generation-1, TaskRunning, atStep)
		putPlanThenMoveTasks(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(stopped.Key, stopped.Generation, TaskRunning, atStep)
		putPlanThenMoveTasks(t, tx, v, tasks, steps)
		ended := stepRun(t, tx, stopped.Key, stopped.Generation, "a", atStep, "checker")
		must(t, records.StopTask(ctx, tx, taskOf(t, tx, stopped.Key, stopped.Generation, "a").ID, "the owner stopped it"))
		if ok, err := endTestRun(ctx, tx, ended.Ref); err != nil || !ok {
			t.Fatalf("end the run the stop of %s ended = %t, %v", stopped.Key, ok, err)
		}
		for i, issue := range issues {
			seedAt(t, tx, issue, issue.Phase)
			must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: i, AdmittedAt: planGivenAt}))
		}
	})

	recorded := map[string]string{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: "", stopped.Key: "checker"}
	inTx(t, st, func(tx pgx.Tx) {
		for key, wanted := range recorded {
			var got string
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, key).Scan(&got))
			if got != wanted {
				t.Errorf("the write of %s recorded the observed step role %q, want %q", key, got, wanted)
			}
		}
	})

	want := map[string]claim.Role{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: ""}
	inTx(t, st, func(tx pgx.Tx) {
		reads := map[string]func() ([]Issue, error){
			"Issues":        func() ([]Issue, error) { return records.Issues(ctx, tx) },
			"LiveIssues":    func() ([]Issue, error) { return records.LiveIssues(ctx, tx, running.Project) },
			"SlottedIssues": func() ([]Issue, error) { return records.SlottedIssues(ctx, tx, running.Project) },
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
					if got := roleAtStep(issue); got != wanted {
						t.Errorf("%s reads %s with the role %q at step, want %q", name, issue.Key, got, wanted)
					}
				}
			}
			if len(seen) != len(want) {
				t.Errorf("%s read %d of the %d issues, so it proves nothing of the others: %v", name, len(seen), len(want), seen)
			}
		}

		read, err := records.Issue(ctx, tx, running.Key)
		must(t, err)
		if got := roleAtStep(*read); got != "checker" {
			t.Errorf("RunningAt(step) of %s names %q, want checker", running.Key, got)
		}
		if got := read.RunningAt(phase.Implementing); len(got) != 0 {
			t.Errorf("RunningAt(implementing) of %s = %+v, want none: its task stands at step 2", running.Key, got)
		}
		if !KeepsSlot(*read) || !AtWork(*read, TreeGate{}) {
			t.Errorf("an issue at step keeps its slot %t and is at work %t, want both", KeepsSlot(*read), AtWork(*read, TreeGate{}))
		}
		heldRead, err := records.Issue(ctx, tx, held.Key)
		must(t, err)
		if got := heldRead.RunningAt(phase.Held); len(got) != 0 {
			t.Errorf("RunningAt(held) of %s = %+v, want none: no step runs at a hold", held.Key, got)
		}
		if got := heldRead.RunningAt(heldRead.Hold.From); len(got) != 1 || got[0].Role != "checker" {
			t.Errorf("RunningAt(%s) of %s, held from it, = %+v, want the checker's step, which the issue's hold holds", heldRead.Hold.From, held.Key, got)
		}
		if !KeepsSlot(*heldRead) {
			t.Errorf("an issue held from step keeps no slot, want it to keep the slot of step")
		}
	})
}

// roleAtStep is the role of issue's first running step at step, "" where none runs there.
func roleAtStep(issue Issue) claim.Role {
	if at := issue.RunningAt(phase.Step); len(at) > 0 {
		return at[0].Role
	}
	return ""
}

// A step that waits for its agent is no running step (Issue.Running, pods.RunningColumn), and its
// start, whose delivery opens its run, has not been delivered, so the role each write of an issue's
// standing records in issues.observed_step_role (stepRoleSQL, over the open runs) is never the
// role of a step that waits: tasks a and b of LEGION-213, at step, stand at their second steps, a
// at its checker's, which waits for its agent, and b at its critic's, whose run is open. Written
// while a waits, the issue records critic, b's role, though a comes first in task id order;
// written again once a's wait has ended and its delivered start opened its run, it records checker,
// a's.
//
// The fault it catches is the recorded role read from a running task's place rather than from its
// open run, a role the issue's running steps never hold while a waits (its control: stepRoleSQL
// as the release before wrote it, the role of the plan_steps row at the place of each running task
// at step, under which the issue records checker while a waits).
func TestAStepThatWaitsForItsAgentIsNoStepRoleTheIssueRecords(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture("LEGION-213")
	issue.Phase = phase.Step
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	var tasks []PlanTask
	var steps []PlanStep
	for id, second := range map[string]string{"a": "checker", "b": "critic"} {
		tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Check " + id + ".", State: TaskRunning, Place: at})
		steps = append(steps,
			PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
			PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 2, Role: second, Type: "review"})
	}
	recorded := func() string {
		t.Helper()
		var got string
		inTx(t, st, func(tx pgx.Tx) {
			seedAt(t, tx, issue, issue.Phase)
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, issue.Key).Scan(&got))
		})
		return got
	}
	since := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		putPlanThenMoveTasks(t, tx, v, tasks, steps)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAgent, &since))
		stepRun(t, tx, issue.Key, issue.Generation, "b", at, "reviewer")
	})
	if got := recorded(); got != "critic" {
		t.Fatalf("%s with a's checker step waiting records the step role %q, want %q, b's running step", issue.Key, got, "critic")
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitNone, nil))
		stepRun(t, tx, issue.Key, issue.Generation, "a", at, "checker")
	})
	if got := recorded(); got != "checker" {
		t.Fatalf("%s with a's wait ended records the step role %q, want %q, a's step first in task id order", issue.Key, got, "checker")
	}
}

// An issue at step records the role of the custom step in its own scope (stepRoleSQL),
// selected from its stored runs (Issue.RunWorkerAt), whatever the count of its tasks at a step.
// Each issue below has tasks a and b at their second steps and is written after their runs start:
//
//   - LEGION-214 has two tasks at the phase step, a at its checker's step and b at its linter's,
//     and records checker, a's, the first in task id order;
//   - LEGION-215 has one task there while another runs another step: a at its tester's step, which
//     runs as testing, and b at its checker's, which puts the issue at step, since the workflow
//     ranks step before testing (its issuePhaseOfTasks). It records checker, b's, though a comes
//     first in task id order.
//
// The fault it catches is a step role read from every task of the issue at a step, not from the
// step of its own scope: the first task at any step in task id order records tester for
// LEGION-215. Its control is observed_step_role written by one subquery over every task at a step,
// with no order and no limit, under which the write of LEGION-214 is refused: more than one row
// returned by a subquery used as an expression.
func TestAnIssueAtStepRecordsTheStepRoleOfItsOwnScope(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	for _, tc := range []struct {
		key string
		// a and b are the roles of the second steps of tasks a and b, each after the implementer's.
		a, b string
		want claim.Role
	}{
		{key: "LEGION-214", a: "checker", b: "linter", want: "checker"},
		{key: "LEGION-215", a: "tester", b: "checker", want: "checker"},
	} {
		issue := issueFixture(tc.key)
		issue.Phase = phase.Step
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, task := range []struct{ id, second string }{{"a", tc.a}, {"b", tc.b}} {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1, BlockText: "Check " + task.id + ".",
				State: TaskRunning, Place: at})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 2, Role: task.second, Type: "testing"})
		}
		inTx(t, st, func(tx pgx.Tx) {
			putPlanThenMoveTasks(t, tx, v, tasks, steps)
			for _, task := range []struct{ id, second string }{{"a", tc.a}, {"b", tc.b}} {
				stepRun(t, tx, issue.Key, issue.Generation, task.id, at, claim.Agent(task.second))
			}
			seedAt(t, tx, issue, phase.Step)
		})
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s is not recorded after its write", issue.Key)
			}
			runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
			must(t, err)
			if worker := read.RunWorkerAt(runs, "", phase.Step); read.ObservedStepRole != tc.want || worker != tc.want {
				t.Errorf("%s at step records the step role %q with %q working its step, want %q, the step of its own scope",
					issue.Key, read.ObservedStepRole, worker, tc.want)
			}
		})
	}
}

// The read of an issue serves a step role where the issue's step-run rows put it at step, and
// none where they put it at any other phase, whatever the copy of its phase (issues.phase) says,
// which only the workflow's one writer keeps. Each issue below runs the plan `implementer checker`
// for each task, the checker's run of its task open, and its copy is written over by hand to name
// another phase than its rows put it at:
//
//   - The first issue's one task a stands at its checker's step, so its rows put it at step: its copy
//     says implementing, and it reads checker;
//   - The second issue's task a stands at its implementer's step and b at its checker's: step ranks as
//     implementing and a comes first in task id order, so its rows put it at implementing (the
//     workflow's issuePhaseOfTasks): its copy says step, and it reads no step role.
//
// The fault it catches is the step role's gate read from issues.phase (its control:
// observedStepRoleColumn as the release before wrote it, under which the first issue reads none and
// the second reads checker).
func TestAnIssuesStepRoleIsGatedByItsRowsAndNotTheCopyOfItsPhase(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	for _, tc := range []struct {
		key string
		// places is the place of each task of the issue, in task id order.
		places []TaskPlace
		copied phase.Phase
		want   claim.Role
	}{
		{key: "LEGION-216", places: []TaskPlace{{Kind: PlaceStep, Position: 2}}, copied: phase.Implementing, want: "checker"},
		{key: "LEGION-217", places: []TaskPlace{{Kind: PlaceStep, Position: 1}, {Kind: PlaceStep, Position: 2}}, copied: phase.Step},
	} {
		issue := issueFixture(tc.key)
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		ids := []string{"a", "b"}[:len(tc.places)]
		for i, id := range ids {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Check " + id + ".",
				State: TaskRunning, Place: tc.places[i]})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 2, Role: "checker", Type: "review"})
		}
		inTx(t, st, func(tx pgx.Tx) {
			putPlanThenMoveTasks(t, tx, v, tasks, steps)
			for i, id := range ids {
				if tc.places[i].Position == 2 {
					stepRun(t, tx, issue.Key, issue.Generation, id, tc.places[i], "checker")
				}
			}
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
			_, err := tx.Exec(ctx, `update issues set phase = $2 where key = $1`, issue.Key, string(tc.copied))
			must(t, err)
		})
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s is not recorded after its write", issue.Key)
			}
			if read.Phase != tc.copied {
				t.Fatalf("UNKNOWN: %s reads the copy of its phase %s, want %s, the copy written over: the case's premise", issue.Key, read.Phase, tc.copied)
			}
			if read.ObservedStepRole != tc.want {
				t.Errorf("%s reads the step role %q with its copy at %s, want %q, from where its rows put it", issue.Key, read.ObservedStepRole, tc.copied, tc.want)
			}
		})
	}
}
