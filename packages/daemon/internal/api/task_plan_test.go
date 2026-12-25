package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type taskPlanDispatch struct {
	*statusRecorder
	put []dispatch.TaskPlanWrite
}

func (d *taskPlanDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{Issue: issue, Project: testProject}, nil
}

func (d *taskPlanDispatch) PutTaskPlan(_ context.Context, _, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	d.put = append(d.put, write)
	return dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group,
		ArtifactID: &write.ArtifactID, Version: &write.Version, Tasks: write.Tasks}, nil
}

func roleTask(id, role, workspace string) dispatch.DocumentBlock {
	attributes := map[string]string{"role": role}
	if workspace != "" {
		attributes["workspace"] = workspace
	}
	return dispatch.DocumentBlock{ID: id, BlockID: "block-" + id, Type: plan.TaskBlockType, Attributes: attributes, Text: "Do the change."}
}

// A plan that asks for a pod of a task's own is refused, naming that task, on a deployment that
// runs no pods, and Dispatch is asked to select nothing. On a deployment that runs pods the same
// plan is selected with the task's choice as written, and a worktree task is refused on neither.
func TestRegisterTaskPlanRefusesAPodTaskWhereTheDeploymentRunsNoPods(t *testing.T) {
	t.Parallel()
	tmux := plan.Deployment{Roles: plan.BuiltinRoles()}
	pods := plan.Deployment{Roles: plan.BuiltinRoles(), PodSlots: true}
	podRefused := PlanReason{Task: "d", Reason: "task d asks for a pod of its own, and this deployment runs no pods."}
	for _, tc := range []struct {
		name       string
		deployment plan.Deployment
		blocks     []dispatch.DocumentBlock
		refused    []PlanReason
		workspaces map[string]string
	}{
		{"a pod task without pods", tmux, []dispatch.DocumentBlock{roleTask("a", "implementer", ""), roleTask("d", "implementer", "pod")},
			[]PlanReason{podRefused}, nil},
		{"a pod task with pods", pods, []dispatch.DocumentBlock{roleTask("a", "implementer", ""), roleTask("d", "implementer", "pod")},
			nil, map[string]string{"a": "", "d": "pod"}},
		{"a worktree task without pods", tmux, []dispatch.DocumentBlock{roleTask("a", "implementer", ""), roleTask("b", "implementer", "worktree")},
			nil, map[string]string{"a": "", "b": "worktree"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, facts, statuses := planHarness(t)
			tasks := &taskPlanDispatch{statusRecorder: statuses}
			h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
				Handlers: []intake.Handler{facts}, Dispatch: tasks, Deployment: tc.deployment}).Handler
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 4, tc.blocks...)

			answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)

			if tc.refused != nil {
				assertPlanRefused(t, answer, tc.refused...)
				if len(tasks.put) != 0 {
					t.Fatalf("the refused plan was sent to Dispatch: %+v", tasks.put)
				}
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("register = %d %s, want 200", answer.Code, answer.Body)
			}
			if len(tasks.put) != 1 {
				t.Fatalf("Dispatch was asked to select %d plans, want 1", len(tasks.put))
			}
			written := map[string]string{}
			for _, task := range tasks.put[0].Tasks {
				written[task.ID] = ""
				if task.Workspace != nil {
					written[task.ID] = *task.Workspace
				}
			}
			if !reflect.DeepEqual(written, tc.workspaces) {
				t.Fatalf("the selected tasks' workspaces = %v, want %v", written, tc.workspaces)
			}
		})
	}
}
