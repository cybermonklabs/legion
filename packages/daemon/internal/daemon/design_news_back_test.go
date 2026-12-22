package daemon

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// planSteps writes the plan the owner gave key for generation 1: one task, a, whose steps are
// words, each `role` or `role:key`, standing at its step position.
func (r *newsReconcileRig) planSteps(key string, position int, words ...string) {
	r.t.Helper()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, reconcileRoot, claim.RoleArchitect), GivenAt: time.Now().UTC().Add(-time.Hour)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: position}}
	roles := planwords.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agent, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: i + 1, Role: role, AgentKey: agent,
			Type: roles[role].Type})
	}
	r.inTx(func(tx pgx.Tx) error { return r.records.PutPlan(r.ctx, tx, version, []record.PlanTask{task}, steps) })
}

// The answer to the news of an issue in accepting names the phases a move back of it reaches,
// which the send reads from the issue's own task (moveBackOf), in each order a task's steps run:
// the default steps, which hold no plan, reach planning, implementing, testing and reviewing; the
// plan `implementer reviewer acceptance:owner` reaches implementing and reviewing; and the plan
// `implementer acceptance:owner tester`, whose tester follows the acceptance, reaches implementing
// alone. The root architect's summary reads them for a member it answers itself
// (workflow.NewsYouAnswer) and for no other member. A task that runs `acceptance:owner` first, as a
// task that needs other tasks and has no step of the type implementation may, reaches no phase,
// and its draft carries that empty move back. A member in accepting whose task holds no
// acceptance is an error. Read from the default steps, the answer would name the first case's
// phases in every case.
//
// The fault the acceptance-first row catches is that task's news refused at its send (its
// control: workflow.MoveBackTargets's `if at < 0 {` read as `if at < 1 {`, under which moveBackOf
// answers an error for it).
func TestTheAcceptingAnswerReadsTheTasksStepsBeforeTheAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		position   int
		steps      []string
		want       []phase.Phase
		renderWant []string
	}{
		{name: "the default steps", want: []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing}},
		{name: "implementer reviewer acceptance:owner", position: 3, steps: []string{"implementer", "reviewer", "acceptance:owner"},
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "implementer acceptance:owner tester", position: 2, steps: []string{"implementer", "acceptance:owner", "tester"},
			want: []phase.Phase{phase.Implementing}},
		{name: "acceptance:owner first", position: 1, steps: []string{"acceptance:owner", "tester"}, want: []phase.Phase{}},
		{name: "first of two acceptances", position: 1, steps: []string{"acceptance:owner", "implementer", "implementer", "tester", "acceptance:owner"},
			want: []phase.Phase{}},
		{name: "last of two acceptances", position: 5, steps: []string{"acceptance:owner", "implementer", "implementer", "tester", "acceptance:owner"},
			want:       []phase.Phase{phase.Accepting, phase.Implementing, phase.Implementing, phase.Testing},
			renderWant: []string{"implementing (`return_to: 2`)", "implementing (`return_to: 3`)"}},
		{name: "one acceptance after repeated implementing", position: 3, steps: []string{"implementer", "implementer", "acceptance:owner"},
			want:       []phase.Phase{phase.Implementing, phase.Implementing},
			renderWant: []string{"implementing (`return_to: 1`)", "implementing (`return_to: 2`)"}},
		{name: "a task with no acceptance", position: 2, steps: []string{"implementer", "reviewer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileRoot, "", phase.Implementing)
			child := r.member(reconcileChild, reconcileRoot, phase.Accepting)
			task := planwords.DefaultTask
			if tc.steps != nil {
				r.planSteps(reconcileChild, tc.position, tc.steps...)
				task = "a"
			}
			if tc.want == nil {
				r.inTx(func(tx pgx.Tx) error {
					if back, err := moveBackOf(r.ctx, tx, r.records, child, task); err == nil {
						t.Errorf("the move back of %s in accepting on a task with no acceptance = %v, want an error", reconcileChild, back)
					}
					return nil
				})
				return
			}
			r.told(reconcileRoot, record.AudienceHolder, 5)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, "", 0)

			var drafts []memberDraft
			r.inTx(func(tx pgx.Tx) error {
				back, err := moveBackOf(r.ctx, tx, r.records, child, task)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(back, tc.want) {
					t.Errorf("the move back of %s reaches %v, want %v", reconcileChild, back, tc.want)
				}
				if len(tc.renderWant) != 0 {
					text := workflow.RenderNews(workflow.News{Audience: record.AudienceHolder, Issue: child.Key, Phase: phase.Accepting, Back: back,
						Items: []workflow.NewsChange{{Changes: record.DesignChanges{VersionPair: record.VersionPair{ArtifactID: "spec", From: 1, To: 2}}}}})
					for _, move := range tc.renderWant {
						if !strings.Contains(text, move) {
							t.Errorf("the accepting owner's news omits the move to %q:\n%s", move, text)
						}
					}
				}
				root, err := r.records.Issue(r.ctx, tx, reconcileRoot)
				if err != nil {
					return err
				}
				drafts, err = readTreeMembers(r.ctx, tx, r.records, config.DesignGateRootIssues.Steps(), record.NewNewsClaims(*root, nil))
				return err
			})
			for _, draft := range drafts {
				switch {
				case draft.issue.Key == reconcileChild && (draft.state != workflow.NewsYouAnswer || !reflect.DeepEqual(draft.back, tc.want)):
					t.Errorf("the summary's draft of %s is %q with move back %v, want %q with %v", reconcileChild, draft.state, draft.back,
						workflow.NewsYouAnswer, tc.want)
				case draft.issue.Key != reconcileChild && draft.back != nil:
					t.Errorf("the summary's draft of %s carries move back %v, want none: the root architect answers it no move back", draft.issue.Key, draft.back)
				}
			}
		})
	}
}
