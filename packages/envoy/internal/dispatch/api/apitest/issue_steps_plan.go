//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type StepsTask struct {
	Task    string
	Needs   *[]string
	Planned []string
	Runs    []string
}

func StepsTasks(read model.IssueSteps) []StepsTask {
	tasks := make([]StepsTask, len(read.Tasks))
	for index, task := range read.Tasks {
		tasks[index] = StepsTask{Task: task.Task, Needs: task.Needs}
		for _, step := range task.Planned {
			tasks[index].Planned = append(tasks[index].Planned, fmt.Sprintf("%d %s %s", step.Step, step.Name, step.State))
		}
		for _, step := range task.Steps {
			tasks[index].Runs = append(tasks[index].Runs, step.ID)
		}
	}
	return tasks
}

func NotStarted(names ...string) []string {
	planned := make([]string, len(names))
	for index, name := range names {
		planned[index] = fmt.Sprintf("%d %s not started", index+1, name)
	}
	return planned
}

func StartRun(t *testing.T, handler http.Handler, project, issue, task, role string, place int, generation int, started time.Time) string {
	t.Helper()
	id := uuid.NewString()
	PutStepOK(t, handler, issue, id, map[string]any{
		"actor": DaemonSessionOf(project), "task": task, "step": place, "kind": "step", "role": role,
		"generation": generation, "started_at": started,
	})
	return id
}
