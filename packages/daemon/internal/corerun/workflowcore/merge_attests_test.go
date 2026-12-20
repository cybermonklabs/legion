package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// attestingLine is what the premise reads of a loaded task: its id, the phase of each place of its
// line, and each place of its line that attests and is no merge.
type attestingLine struct {
	id      string
	phases  []workflow.Phase
	attests []int64
}

// The premise of the Lean copy's loader contract that a step that attests is no merge: in each
// state the loader gives from the store, no place of a task's line both attests
// (workflow.LineStep.Attests) and is a merge. The loader sets Attests only at the place of a plan
// step (lineSteps, record.AttestingStep: a step of the type testing or review, not the acceptance
// and not the owner's), and the merge, at plan place 0, is no such place. Each case loads lines
// that hold steps of the types testing and review and a merge:
//   - a run with no plan rows, whose one line is today's (linesOf), and the default plan of today's
//     steps the seed of an issue at its merge writes (recordtest.SeedAt), its task at its merge;
//   - a plan whose one task tests, reviews and takes the acceptance, the merge after the retro, and
//     the same plan on an attesting run, the merge beside the retro;
//   - a sink task with no steps, whose line on an attesting run is the merge alone, and on a run of
//     the release before the retro and the merge;
//   - two merging tasks, one at its retro and one at its merge (linesOf);
//   - a step stored under the merger's role, which attests and is a step, not a merge.
//
// The control: each case's tasks load with the phases and the attesting places it names, and in
// each case a step of the type testing and one of the type review attest, so no case passes with
// no merge or with no step that attests.
func TestALoadedMergeStepNeverAttests(t *testing.T) {
	t.Parallel()
	impl, test, review, accept := workflow.Implementing, workflow.Testing, workflow.Reviewing, workflow.Accepting
	retro, merge := workflow.Retro, workflow.Merging
	checks := []string{"implementer", "tester", "reviewer"}
	accepted := []string{"implementer", "tester", "reviewer", "acceptance"}
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		attests bool
		tasks   []contractTask
		stand   func(ctx context.Context, tx pgx.Tx) error
		want    []attestingLine
	}{
		{name: "a run with no plan rows", at: phase.Admitted, want: []attestingLine{
			{phases: []workflow.Phase{workflow.Planning, impl, test, review, accept, retro, merge}, attests: []int64{3, 4}},
		}},
		{name: "the default plan", at: phase.Merging, want: []attestingLine{
			{id: plan.DefaultTask, phases: []workflow.Phase{workflow.Planning, impl, test, review, accept, retro, merge}, attests: []int64{3, 4}},
		}},
		{name: "a plan with the merge after the retro", at: phase.Admitted,
			tasks: []contractTask{{id: "t", roles: accepted}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "t", contractMerge, record.TaskRunning)
			},
			want: []attestingLine{{id: "t", phases: []workflow.Phase{impl, test, review, accept, retro, merge}, attests: []int64{2, 3}}}},
		{name: "a plan with the merge beside the retro", at: phase.Admitted, attests: true,
			tasks: []contractTask{{id: "t", roles: accepted}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "t", contractMerge, record.TaskRunning)
			},
			want: []attestingLine{{id: "t", phases: []workflow.Phase{impl, test, review, accept, merge}, attests: []int64{2, 3}}}},
		{name: "a sink whose line is the merge alone", at: phase.Admitted, attests: true,
			tasks: []contractTask{{id: "a", roles: checks}, {id: "s", needs: []string{"a"}}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(3), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "s", contractMerge, record.TaskRunning)
			}, want: []attestingLine{
				{id: "a", phases: []workflow.Phase{impl, test, review}, attests: []int64{2, 3}},
				{id: "s", phases: []workflow.Phase{merge}},
			}},
		{name: "a sink whose line is the retro and the merge", at: phase.Admitted,
			tasks: []contractTask{{id: "a", roles: checks}, {id: "s", needs: []string{"a"}}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(3), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "s", contractMerge, record.TaskRunning)
			}, want: []attestingLine{
				{id: "a", phases: []workflow.Phase{impl, test, review}, attests: []int64{2, 3}},
				{id: "s", phases: []workflow.Phase{retro, merge}},
			}},
		{name: "two merging tasks", at: phase.Admitted,
			tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: checks}, {id: "b", roles: checks}, {id: "c", roles: checks}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "c", contractStep(3), record.TaskDone); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractRetro, record.TaskRunning); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, want: []attestingLine{
				{id: "a", phases: []workflow.Phase{impl, test, review, retro, merge}, attests: []int64{2, 3}},
				{id: "b", phases: []workflow.Phase{impl, test, review, retro, merge}, attests: []int64{2, 3}},
				{id: "c", phases: []workflow.Phase{impl, test, review}, attests: []int64{2, 3}},
			}},
		{name: "a step stored under the merger's role", at: phase.Admitted,
			tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer", "tester", "reviewer"}}},
			stand: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "x", contractStep(1), record.TaskRunning)
			},
			want: []attestingLine{
				{id: "x", phases: []workflow.Phase{workflow.StepPhase, impl, test, review, retro, merge}, attests: []int64{1, 3, 4}},
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.at, nil)
			if tc.tasks != nil {
				r.write(func(ctx context.Context, tx pgx.Tx) error { return putContractPlan(ctx, tx, tc.attests, tc.tasks...) })
				r.write(tc.stand)
			}
			s := r.load(workflow.Event{})
			var got []attestingLine
			var attested []string
			types := map[string]bool{}
			for _, task := range s.Tasks {
				read := attestingLine{id: task.ID}
				for i, step := range task.Line {
					read.phases = append(read.phases, step.Phase)
					switch {
					case step.Attests && step.Phase == workflow.Merging:
						t.Errorf("task %q's merge at place %d attests (%+v): a step that attests is a merge", task.ID, i+1, step)
					case step.Attests:
						read.attests = append(read.attests, int64(i+1))
						types[step.Type] = true
						attested = append(attested, fmt.Sprintf("%q@%d %s %s/%s", task.ID, i+1, step.Phase, step.Role, step.Type))
					}
				}
				got = append(got, read)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the tasks load as %+v, want %+v: this case proves nothing", got, tc.want)
			}
			if !types[string(plan.TypeTesting)] || !types[string(plan.TypeReview)] {
				t.Errorf("the steps that attest are of the types %v, want a step of the type testing and one of the type review: this case proves nothing", types)
			}
			t.Logf("attesting steps: %s", strings.Join(attested, ", "))
		})
	}
}
