package workflowcore_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// reentryAcceptance is the owner's acceptance of the task default on the plan putAcceptTesterPlan
// writes: its step place 2.
var reentryAcceptance = record.TaskPlace{Kind: record.PlaceStep, Position: 2}

// putAcceptTesterPlan writes version 1 of the plan of the issue's generation 7: the one task
// default, waiting at no act, whose steps are the implementer, the owner's acceptance (the role
// acceptance under the key owner, as plan.Supported takes it) and the tester, each of its role's
// type (plan.BuiltinRoles), with no attestation. Its line puts a step after the acceptance, so a
// fail of that step can send the work back into the acceptance; today's steps put none there.
func putAcceptTesterPlan(ctx context.Context, tx pgx.Tx) error {
	records, roles := record.NewStore(), plan.BuiltinRoles()
	version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	task := record.PlanTask{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, PlanVersion: 1, BlockText: "Do the work.",
		State: record.TaskWaiting}
	var steps []record.PlanStep
	for i, role := range []string{"implementer", "acceptance", "tester"} {
		step := record.PlanStep{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: i + 1, Role: role, Type: roles[role].Type}
		if role == "acceptance" {
			step.AgentKey = "owner"
		}
		steps = append(steps, step)
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

// A task sent back into an acceptance the owner signed off on an earlier visit stands there
// unsigned. The store clears a place's sign-off only when that place's next run starts (the run
// start's cleared_sign_off, record/step_starts.go) or when the move into merging takes it
// (record.Store.ClearSignOff), and the owner's acceptance starts no run, so the sign-off of the
// earlier visit still stands when the task comes back; the loader presents it as the acceptance's
// row completed (signOffRows).
//
// The plan puts the tester after the acceptance (putAcceptTesterPlan). The task stands at the
// tester's place 3, running under the tester's entry 1, and the record holds the sign-off of the
// acceptance, place 2, at the issue's generation 7, made on the earlier visit. The tester fails,
// naming place 2 to return to. After that report the task stands at the acceptance with no wait, and
// the record holds no sign-off of place 2: the earlier visit's sign-off moved the task neither in the
// report's own step nor at a later Settle, which reads the record afresh. The control: a sign-off of
// this visit and a Settle move the task on to its tester.
func TestASignOffOfAnEarlierVisitDoesNotMoveATaskThatReentersTheAcceptance(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putAcceptTesterPlan(ctx, tx); err != nil {
			return err
		}
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Testing)
		return err
	})
	report := testerFail(t, r)
	report.ReturnTo = 2
	// The sign-off is written after the seed and the tester's entry: each start of a run at place 2
	// clears the place's sign-off, as the next start of the acceptance would.
	earlier := epoch.Add(-2 * time.Hour)
	signOff := func(at time.Time) {
		t.Helper()
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, plan.DefaultTask)
			if err != nil {
				return err
			}
			return records.MarkSignedOff(ctx, tx, id, reentryAcceptance, at)
		})
	}
	signOff(earlier)
	marks := func() int {
		t.Helper()
		return r.count(`select count(*) from step_sign_offs where issue = $1 and task = $2 and kind = 'step' and place = 2`, issueKey, plan.DefaultTask)
	}

	before := r.load(workflow.Event{})
	if len(before.Tasks) != 1 || len(before.Tasks[0].Line) < 3 {
		t.Fatalf("the issue loads the tasks %+v, want one task on a line of at least three places: this case proves nothing", before.Tasks)
	}
	task, accept := before.Tasks[0], before.Tasks[0].Line[1]
	if accept.Phase != workflow.Accepting || !accept.Owner || accept.Role != workflow.Architect || task.Line[2].Phase != workflow.Testing ||
		task.At != 3 || task.State != workflow.TaskRunning || task.Wait != "" || before.Attests {
		t.Fatalf("the issue loads the task at %d (%s, wait %q) on the line %+v, attesting %t; want it running with no wait at its tester, place 3, past the owner's acceptance at place 2, on a plan that does not attest: this case proves nothing",
			task.At, task.State, task.Wait, task.Line, before.Attests)
	}
	signed := workflow.Row{Task: plan.DefaultTask, Place: 2, Role: workflow.Architect, Completed: ms(earlier)}
	if !slices.ContainsFunc(before.Rows, func(row workflow.Row) bool { return reflect.DeepEqual(row, signed) }) || marks() != 1 {
		t.Fatalf("the issue loads the rows %+v and the record holds %d sign-offs of place 2; want the row %+v from the one sign-off of the earlier visit: this case proves nothing",
			before.Rows, marks(), signed)
	}

	returned := r.apply(report.Key, workflow.NewReport(0, report))
	after := r.load(workflow.Event{})
	t.Logf("after the tester's fail: the task at %d (%s, wait %q); effects %v; rows %+v", after.Tasks[0].At, after.Tasks[0].State,
		after.Tasks[0].Wait, kindsOf(workflowEffects(returned.Effects)), after.Rows)
	if a := after.Tasks[0]; a.At != 2 || a.State != workflow.TaskRunning || a.Wait != "" {
		t.Fatalf("after the tester's fail to place 2 the task stands at %d (%s, wait %q); want it running at the acceptance, 2, with no wait: the earlier visit's sign-off (made %s) moved it on",
			a.At, a.State, a.Wait, earlier)
	}
	if n := marks(); n != 0 {
		t.Fatalf("after the tester's fail to place 2 the record holds %d sign-offs of place 2; want none: the entry into the acceptance cleared the earlier visit's completion, and a later load would read the sign-off as this visit's", n)
	}

	r.apply("sign-off-reentry:settle", workflow.NewSettle(0))
	if a := r.load(workflow.Event{}).Tasks[0]; a.At != 2 || a.Wait != "" {
		t.Fatalf("after a Settle the task stands at %d (wait %q); want it still at the acceptance, 2, waiting for a sign-off of this visit", a.At, a.Wait)
	}

	signOff(epoch.Add(time.Minute))
	moved := r.apply("sign-off-reentry:signed-settle", workflow.NewSettle(0))
	if a := r.load(workflow.Event{}).Tasks[0]; a.At != 3 {
		t.Errorf("control: after a sign-off of this visit and a Settle the task stands at %d (%s, wait %q), effects %v; want it moved on to its tester, 3",
			a.At, a.State, a.Wait, kindsOf(workflowEffects(moved.Effects)))
	}
}

// The save deletes the sign-off of an acceptance whose mark the step removed (saveSignOffs), as the
// core's entry into the acceptance clears a sign-off of an earlier visit (clearAcceptance: the mark
// leaves State.SignOffs and the row's completion, its synthetic view, is cleared with it). The
// reentry above cannot tell that deletion apart: the apply that enters the acceptance also starts
// the acceptance's run, whose start clears the place's sign-off itself. Here the task default stands
// at its acceptance, place 5, whose run is open, and the record holds the place's sign-off at
// generation 7; a step scripted over the adapter (carry) starts no run. A step that leaves the
// acceptance's mark keeps the sign-off, which is the control that nothing else of the apply deletes
// it; a step that clears the mark deletes it (S7: the save reads the marks, not the rows).
func TestTheSaveDeletesTheSignOffOfAClearedAcceptance(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	signedAt := epoch.Add(-time.Hour)
	acceptance := record.TaskPlace{Kind: record.PlaceStep, Position: 5}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, plan.DefaultTask)
		if err != nil {
			return err
		}
		return records.MarkSignedOff(ctx, tx, id, acceptance, signedAt)
	})
	marks := func() int {
		t.Helper()
		return r.count(`select count(*) from step_sign_offs where issue = $1 and task = $2 and kind = 'step' and place = 5`, issueKey, plan.DefaultTask)
	}
	signed := workflow.Row{Task: plan.DefaultTask, Place: 5, Role: workflow.Architect, Completed: ms(signedAt)}
	loaded := r.load(workflow.Event{})
	if len(loaded.Tasks) != 1 || loaded.Tasks[0].At != 5 || loaded.Tasks[0].Line[4].Phase != workflow.Accepting ||
		!slices.ContainsFunc(loaded.Rows, func(row workflow.Row) bool { return reflect.DeepEqual(row, signed) }) || marks() != 1 {
		t.Fatalf("the issue loads the tasks %+v and the rows %+v, and the record holds %d sign-offs of place 5; want the task at its acceptance, 5, with the row %+v of the one sign-off: this case proves nothing",
			loaded.Tasks, loaded.Rows, marks(), signed)
	}
	if !slices.ContainsFunc(loaded.SignOffs, func(m workflow.SignOffMark) bool { return m.Task == plan.DefaultTask && m.Place == 5 }) {
		t.Fatalf("the issue loads the marks %+v; want the sign-off of place 5 among them: this case proves nothing", loaded.SignOffs)
	}
	r.carry("sign-off-save:unchanged", nil)
	if n := marks(); n != 1 {
		t.Fatalf("after a step that leaves the acceptance's row the record holds %d sign-offs of place 5, want the one it held: this case proves nothing", n)
	}
	r.carry("sign-off-save:cleared", func(s *workflow.State) {
		for i, row := range s.Rows {
			if row.Task == plan.DefaultTask && row.Place == 5 && row.Role == workflow.Architect {
				s.Rows[i].Completed = 0
			}
		}
		s.SignOffs = slices.DeleteFunc(slices.Clone(s.SignOffs), func(m workflow.SignOffMark) bool {
			return m.Task == plan.DefaultTask && m.Place == 5
		})
	})
	if n := marks(); n != 0 {
		t.Errorf("after a step that clears the acceptance's completion the record holds %d sign-offs of place 5, want none: the next load reads the cleared sign-off again", n)
	}
	if after := r.load(workflow.Event{}); slices.ContainsFunc(after.Rows, func(row workflow.Row) bool {
		return row.Place == 5 && row.Role == workflow.Architect && row.Completed != 0
	}) {
		t.Errorf("after the cleared completion the issue loads the rows %+v, want no completed row of the acceptance", after.Rows)
	}
}

// The core's entry into an acceptance (enter) and the save (rowIn) read one row per task, place and
// role; the loader's skip of the architect's phases rows keeps it so at the owner's acceptance. Here
// the task default stands at its acceptance, place 5, and the record holds both the place's sign-off
// and an architect's phases row that holds a completion: the load gives the one row of the sign-off.
func TestTheLoaderGivesOneRowPerAcceptanceKey(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting, nil)
	signedAt := epoch.Add(-time.Hour)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, plan.DefaultTask)
		if err != nil {
			return err
		}
		if err := records.MarkSignedOff(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 5}, signedAt); err != nil {
			return err
		}
		phases, err := records.Phases(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		architect := record.PhaseRow{Issue: issueKey, Role: claim.RoleArchitect}
		for _, row := range phases {
			if row.Role == claim.RoleArchitect && row.StepTask == "" && row.StepPlace == 0 {
				architect = row
			}
		}
		architect.Summary, architect.CompletedAt = "an architect's completion", epoch.Add(-2*time.Hour)
		return records.PutPhase(ctx, tx, architect)
	})
	completed := 0
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		phases, err := record.NewStore().Phases(ctx, tx, issueKey)
		for _, row := range phases {
			if row.Role == claim.RoleArchitect && !row.CompletedAt.IsZero() {
				completed++
			}
		}
		return err
	})
	if completed == 0 {
		t.Fatalf("the record holds no architect's phases row with a completion: this case proves nothing")
	}
	var keyed []workflow.Row
	for _, row := range r.load(workflow.Event{}).Rows {
		if row.Task == plan.DefaultTask && row.Place == 5 && row.Role == workflow.Architect {
			keyed = append(keyed, row)
		}
	}
	t.Logf("the load gives %d rows of the acceptance, place 5", len(keyed))
	if len(keyed) != 1 || keyed[0].Completed != ms(signedAt) {
		t.Fatalf("the load gives the rows %+v of the acceptance, place 5; want the one row of the sign-off, completed at %d", keyed, ms(signedAt))
	}
}
