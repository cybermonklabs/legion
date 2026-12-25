package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const inputCheckRole = ":::plan_role{#input-check type=\"testing\"}\nCheck the input revisions and report pass or fail.\n:::\n\n"

func (r *tasksRig) giveTasksPlanWithInputCheck(p tasksPlan) {
	r.t.Helper()
	r.registeredRunning(r.document("plan.md", inputCheckRole+r.planText(p)), 1)
}

var threeOfOneRole = tasksPlan{order: []string{"a", "b", "c", "d"},
	needs: map[string][]string{"a": nil, "b": nil, "c": nil, "d": {"a", "b", "c"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer reviewer", "d": "implementer input-check"},
	text:  map[string]string{"d": prepareTaskText}}

func (r *tasksRig) noStepWaitsForItsAgent(tasks ...string) {
	r.t.Helper()
	var rows map[string]taskRow
	var waiting []string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		rows = r.taskRows()
		waiting = waiting[:0]
		open := 0
		for _, task := range tasks {
			row := rows[task]
			if row.state != record.TaskRunning {
				return false
			}
			if row.wait == record.StepWaitAgent {
				waiting = append(waiting, task)
			} else if row.wait == record.StepWaitNone && row.open {
				open++
			}
		}
		return open == len(tasks) || open == 1 && len(waiting) == len(tasks)-1
	}) {
		r.t.Fatalf("within %s the tasks of %s stood %v: want %v running", stepRecordsWait, r.key, rows, tasks)
	}
	if len(waiting) != 0 {
		r.t.Fatalf("the first steps of tasks %v wait for their agent while another task's step holds it: want each of %v its own agent at one time. The steps: %v. The tasks: %v",
			waiting, tasks, threeOfOneRole.steps, rows)
	}
}
