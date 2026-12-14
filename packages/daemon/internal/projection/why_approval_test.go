package projection

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An issue at work on its slot whose implementation step waits for a person's approval of its
// tree's design (record.StepWaitApproval) and no step of which runs reads `waiting`, with a
// sentence that names the waiting tasks and whose design a person must approve: its own for the
// root, its root's for a member. Each waiting task's own view carries the wait as `approval`.
// The control is an issue whose task waits the same way while a step of another of its tasks
// runs: it is at work, so it reads no answer, though its waiting task's view still says why that
// task waits.
func TestAnImplementationWaitingForApprovalReadsWaiting(t *testing.T) {
	since := projectedAt.Add(-time.Hour)
	waits := func(key, task string) record.PlanTask {
		return record.PlanTask{Issue: key, Generation: 1, Task: task, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, StepWait: record.StepWaitApproval, StepWaitSince: &since}
	}
	runningAt := func(task string) record.RunningStep {
		return record.RunningStep{Task: task, Role: claim.RoleImplementer, Phase: phase.Implementing,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	}
	root := lineIssue("LEGION-10", "LEGION-10", "in_progress", phase.Implementing, "A")
	member := lineIssue("LEGION-11", "LEGION-10", "in_progress", phase.Implementing, "B")
	twoTasks := lineIssue("LEGION-12", "LEGION-10", "in_progress", phase.Implementing, "C")
	working := lineIssue("LEGION-13", "LEGION-10", "in_progress", phase.Implementing, "D")
	working.Running = []record.RunningStep{runningAt("b")}
	store := projectionStore{
		issues: []record.Issue{root, member, twoTasks, working},
		slots: []record.Slot{
			{Issue: "LEGION-10", Index: 0, AdmittedAt: since},
			{Issue: "LEGION-11", Index: 1, AdmittedAt: since},
			{Issue: "LEGION-12", Index: 2, AdmittedAt: since},
			{Issue: "LEGION-13", Index: 3, AdmittedAt: since},
		},
		lifecycles: []string{"LEGION-10"},
		designed:   map[string]time.Time{"LEGION-10": since},
		planTasks: []record.PlanTask{
			waits("LEGION-10", "a"),
			waits("LEGION-11", "a"),
			waits("LEGION-12", "a"), waits("LEGION-12", "b"),
			waits("LEGION-13", "a"),
			{Issue: "LEGION-13", Generation: 1, Task: "b", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		},
		taskActs: map[string]map[string]record.RunningStep{"LEGION-13": {"b": runningAt("b")}},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for key, want := range map[string]*api.WhyView{
		"LEGION-10": {State: api.WhyWaiting, Reason: "Its implementation waits for a person's approval: the implementation step of task a starts " +
			"only once Dispatch shows that a person approved its design."},
		"LEGION-11": {State: api.WhyWaiting, Reason: "Its implementation waits for a person's approval: the implementation step of task a starts " +
			"only once Dispatch shows that a person approved the design of its tree's root, LEGION-10."},
		"LEGION-12": {State: api.WhyWaiting, Reason: "Its implementation waits for a person's approval: the implementation steps of tasks a and b start " +
			"only once Dispatch shows that a person approved the design of its tree's root, LEGION-10."},
		"LEGION-13": nil,
	} {
		view := got.Issues[key]
		switch {
		case want == nil && view.Why != nil:
			t.Errorf("%s carries why %+v, want none: a step of it runs", key, *view.Why)
		case want != nil && (view.Why == nil || *view.Why != *want):
			t.Errorf("%s's why = %+v, want %+v", key, view.Why, *want)
		}
		if len(view.Tasks) == 0 || view.Tasks[0].Wait != string(record.StepWaitApproval) {
			t.Errorf("%s's task views = %+v, want task a's wait %q", key, view.Tasks, record.StepWaitApproval)
		}
	}
}
