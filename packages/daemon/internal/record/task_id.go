package record

import "log/slog"

// TaskID names one plan task of an issue's run (StoredPlan's task id, RunningStep.Task): the task
// whose step a role's claim, a start, a delivery or a phases row is about. A role, an agent or a
// claim never names that step alone: one claim serves each role of an issue
// (SuperviseRequest.ClaimOf, claim.NewToken), and NameAgents gives the role's own name to the
// first agent of a role and no name to the next, so two tasks' steps of one role run on the role's
// one claim and share one agent name. A reader of a task's step therefore takes the task as a
// TaskID, and a TaskID is made only from a non-empty id (TaskOf), so such a reader cannot be called
// with a role, an agent or a claim alone. Its zero value names no task: each function that takes
// one answers for no step with it, never for the role's first step or its latest row.
//
// Data stays a string (RunningStep.Task, SuperviseRequest.PlanTask, supervise.Delivery.PlanTask,
// PhaseRow.StepTask). Only an edge that receives the stored or wire object converts its string
// through TaskOf. Intermediate readers retain TaskID and name taskless operations separately.
type TaskID struct{ id string }

// TaskOf is the TaskID of id, and false for "": a start, a delivery or a row that names no plan
// task.
func TaskOf(id string) (TaskID, bool) {
	return TaskID{id: id}, id != ""
}

// String is the task's id, as the store and the wire write it, "" for the zero TaskID.
func (t TaskID) String() string { return t.id }

// LogValue is the task's id as a string, "" for the zero TaskID: what a log line that names a task
// carries in place of the struct, whose one field is unexported.
func (t TaskID) LogValue() slog.Value { return slog.StringValue(t.id) }

// TaskID is the task whose step s is. A running step always names its task: a run with no plan
// rows runs plan.DefaultTask (RunningOf).
func (s RunningStep) TaskID() TaskID { return TaskID{id: s.Task} }

// TaskID is the task named by the stored plan row.
func (t PlanTask) TaskID() TaskID { return TaskID{id: t.Task} }
