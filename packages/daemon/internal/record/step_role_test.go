package record

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// An issue reads the running step its task stands at, from its plan rows, with the issue: the
// plan `implementer checker` at its second step reads checker at step through Issue, Issues,
// LiveIssues, SlottedIssues and TreeIssues alike, and RunningAt(step) answers it. An issue held from
// that step, its task running under the issue's hold, reads it too, held, so RunningAt of the phase
// its hold left answers checker while RunningAt(held) answers none. An issue with no plan rows of
// its run reads none at step, and so does one whose rows are of another generation. An issue at
// implementing whose task stands at the checker's step reads the checker's step too, whatever its
// phase. An issue at step keeps its slot and is at work.
//
// Each write of an issue records in issues.observed_step_role the role of the step it stands at,
// read from the plan rows as the write finds them: written again after its task moved, as the
// workflow writes an issue after its task, the issue at step, the one held from it and the one
// held from it for its stopped task (HoldTaskStopped, its task TaskStopped) record checker, and
// the issue with no plan rows, the one whose rows are of another generation and the one at
// implementing, which stands at no step, record none. Dispatch publishes that column as the role
// of the step an issue runs or is held from, so a stopped task, which is no running step, still
// gives its issue's step role.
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
	implementing := issueFixture("LEGION-212")
	stopped := issueFixture("LEGION-213")
	stopped.Phase, stopped.Hold = phase.Held, &Hold{From: phase.Step, Reason: HoldTaskStopped}
	issues := []Issue{running, held, bare, earlier, implementing, stopped}
	inTx(t, st, func(tx pgx.Tx) {
		for i, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
			must(t, records.PutSlot(ctx, tx, Slot{Issue: issue.Key, Index: i, AdmittedAt: planGivenAt}))
		}
		atStep := TaskPlace{Kind: PlaceStep, Position: 2}
		v, tasks, steps := checkerPlan(running.Key, running.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(held.Key, held.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(earlier.Key, earlier.Generation-1, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(implementing.Key, implementing.Generation, TaskRunning, atStep)
		putPlan(t, tx, v, tasks, steps)
		v, tasks, steps = checkerPlan(stopped.Key, stopped.Generation, TaskStopped, atStep)
		putPlan(t, tx, v, tasks, steps)
		for _, issue := range issues {
			must(t, records.PutIssue(ctx, tx, issue))
		}
	})

	recorded := map[string]string{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: "", implementing.Key: "", stopped.Key: "checker"}
	inTx(t, st, func(tx pgx.Tx) {
		for key, wanted := range recorded {
			var got string
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, key).Scan(&got))
			if got != wanted {
				t.Errorf("the write of %s recorded the observed step role %q, want %q", key, got, wanted)
			}
		}
	})

	want := map[string]claim.Role{running.Key: "checker", held.Key: "checker", bare.Key: "", earlier.Key: "", implementing.Key: "checker"}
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

// checkerRunning is the running steps of an issue whose one task a stands at the checker's step,
// step 2 of `implementer checker`, which runs as step (RunningStep, as a read of its plan rows
// answers it), on the checker's own claim (RunsAsAgent, as PlaceAgents names it).
var checkerRunning = []RunningStep{{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: "checker", Phase: phase.Step, Agent: "checker", RunsAsAgent: "checker"}}

// DeliveryHolds is the one choice of the judge of what the supervisor asks about: at step, with the
// checker's step running, a task of the implementer's step, which the task has left, holds no
// longer, and a start that brings the implementer back and hands it nothing holds, since it is
// judged by its phase and run alone (BroughtBackHolds). Such a start of an earlier run, or of a
// phase the issue has left, holds no longer; the checker's own task holds; and a claim of no
// recorded issue holds every delivery.
func TestDeliveryHoldsJudgesAStartThatBringsARoleBackByItsPhaseAndRunAlone(t *testing.T) {
	t.Parallel()
	atChecker := &Issue{Key: "LEGION-208", Phase: phase.Step, Generation: 3, Running: checkerRunning}
	for _, tc := range []struct {
		name  string
		issue *Issue
		role  claim.Role
		d     supervise.Delivery
		want  bool
	}{
		{name: "a task of a step the task has left", issue: atChecker, role: claim.RoleImplementer,
			d: supervise.Delivery{Phase: phase.Step, Generation: 3}, want: false},
		{name: "a start that brings back the role of a step the task has left", issue: atChecker, role: claim.RoleImplementer,
			d: supervise.Delivery{Phase: phase.Step, Generation: 3, BringsBack: true}, want: true},
		{name: "a start that brings a role back on an earlier run", issue: atChecker, role: claim.RoleImplementer,
			d: supervise.Delivery{Phase: phase.Step, Generation: 2, BringsBack: true}, want: false},
		{name: "a start that brings a role back to a phase the issue has left", issue: atChecker, role: claim.RoleImplementer,
			d: supervise.Delivery{Phase: phase.Implementing, Generation: 3, BringsBack: true}, want: false},
		{name: "a task of the running step", issue: atChecker, role: "checker",
			d: supervise.Delivery{Phase: phase.Step, Generation: 3}, want: true},
		{name: "a claim of no recorded issue", issue: nil, role: claim.RoleImplementer,
			d: supervise.Delivery{Phase: phase.Step, Generation: 3}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DeliveryHolds(tc.issue, tc.role, tc.d); got != tc.want {
				t.Fatalf("DeliveryHolds(%+v, %s, %+v) = %t, want %t", tc.issue, tc.role, tc.d, got, tc.want)
			}
		})
	}
}

// StepIsOf answers, at phase.Step, for the role of the running step alone: an issue at step whose
// task stands at checker's step, a role of the deployment, answers true for checker and false for
// another role of the deployment and for a role of Legion's. At any other phase it answers true for
// each of them, and the caller's own comparison of the phase decides there. An issue held from step
// answers true for each of them too, since StepIsOf reads the issue's phase, not where it stands
// (StandsAt).
func TestStepIsOfAnswersForTheRunningStepsRoleAlone(t *testing.T) {
	atStep := Issue{Phase: phase.Step, Running: checkerRunning}
	atTesting := Issue{Phase: phase.Testing, Running: checkerRunning}
	heldFromStep := Issue{Phase: phase.Held, Hold: &Hold{From: phase.Step}, Running: checkerRunning}
	for _, tc := range []struct {
		issue Issue
		role  claim.Role
		want  bool
	}{
		{atStep, "checker", true},
		{atStep, "auditor", false},
		{atStep, claim.RoleImplementer, false},
		{atTesting, "checker", true},
		{atTesting, "auditor", true},
		{atTesting, claim.RoleImplementer, true},
		{heldFromStep, "checker", true},
		{heldFromStep, "auditor", true},
		{heldFromStep, claim.RoleImplementer, true},
	} {
		if got := tc.issue.StepIsOf(tc.role); got != tc.want {
			where := "at " + string(tc.issue.Phase)
			if tc.issue.Hold != nil {
				where = "held from " + string(tc.issue.Hold.From)
			}
			t.Errorf("an issue %s whose running step is %s answers StepIsOf(%s) %t, want %t", where, roleAtStep(tc.issue), tc.role, got, tc.want)
		}
	}
}

// roleAtStep is the role of issue's first running step at step, "" where none runs there.
func roleAtStep(issue Issue) claim.Role {
	if at := issue.RunningAt(phase.Step); len(at) > 0 {
		return at[0].Role
	}
	return ""
}

// A step that waits for its agent is no running step (Issue.Running, pods.RunningColumn), so the
// role each write of an issue records in issues.observed_step_role (pods.StepRoleSQL) is never the
// role of a step that waits: tasks a and b of LEGION-213, at step, stand at their second steps, a
// at its checker's, which waits for its agent, and b at its critic's, a role of the deployment
// too, which runs. Written while a waits, the issue records critic, b's role, though a comes first
// in task id order; written again once a's wait has ended, it records checker, a's.
//
// The fault it catches is the recorded role read from a step that waits, a role the issue's
// running steps never hold (its control: pods.StepRoleSQL without the filter of the wait, under
// which the issue records checker while a waits).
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
			must(t, records.PutIssue(ctx, tx, issue))
			must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, issue.Key).Scan(&got))
		})
		return got
	}
	since := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAgent, &since))
	})
	if got := recorded(); got != "critic" {
		t.Fatalf("%s with a's checker step waiting records the step role %q, want %q, b's running step", issue.Key, got, "critic")
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitNone, nil))
	})
	if got := recorded(); got != "checker" {
		t.Fatalf("%s with a's wait ended records the step role %q, want %q, a's step first in task id order", issue.Key, got, "checker")
	}
}

// An issue at step records the role of the step of its own scope (pods.StepRoleSQL), the first
// running step at step that its running steps name (Issue.WorkerAt), whatever the count of its
// tasks at a step. Each issue below stands at step with its tasks a and b at their second steps,
// and is written (PutIssue) after its plan rows and read again:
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
			must(t, records.PutIssue(ctx, tx, issue))
			putPlan(t, tx, v, tasks, steps)
			must(t, records.PutIssue(ctx, tx, issue))
		})
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if read == nil {
				t.Fatalf("%s is not recorded after its write", issue.Key)
			}
			if read.ObservedStepRole != tc.want || read.WorkerAt(phase.Step) != tc.want {
				t.Errorf("%s at step records the step role %q with %q working its step, want %q, the step of its own scope",
					issue.Key, read.ObservedStepRole, read.WorkerAt(phase.Step), tc.want)
			}
		})
	}
}

// PutIssue records the configured deployment role of task b when task a stands at any builtin
// role's step. The candidates come from the canonical definitions, so adding a builtin exercises
// the same write and column read without changing this test.
func TestPutIssueExcludesEveryCanonicalBuiltinFromTheObservedStepRole(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	at := TaskPlace{Kind: PlaceStep, Position: 1}
	for i, builtin := range plan.BuiltinRolesInOrder() {
		t.Run(builtin.Name, func(t *testing.T) {
			issue := issueFixture(fmt.Sprintf("LEGION-%d", 216+i))
			issue.Phase = phase.Step
			v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			var tasks []PlanTask
			var steps []PlanStep
			for _, task := range []struct{ id, role string }{{"a", builtin.Name}, {"b", "checker"}} {
				role := deployment.Roles[task.role]
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1,
					BlockText: "Check " + task.id + ".", State: TaskRunning, Place: at})
				steps = append(steps, PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1,
					Role: role.Name, Type: role.Type})
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.PutIssue(ctx, tx, issue))
				putPlan(t, tx, v, tasks, steps)
				must(t, records.PutIssue(ctx, tx, issue))
			})
			inTx(t, st, func(tx pgx.Tx) {
				var got string
				must(t, tx.QueryRow(ctx, `select observed_step_role from issues where key = $1`, issue.Key).Scan(&got))
				if got != "checker" {
					t.Errorf("PutIssue recorded observed_step_role %q with canonical builtin %q before configured deployment role %q, want %q",
						got, builtin.Name, "checker", "checker")
				}
			})
		})
	}
}
