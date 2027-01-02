package legion

import (
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
)

// StepTasksQuery is the query of GET /api/v2/issues/{key}/step-tasks: one page of the issue's
// tasks.
type StepTasksQuery struct {
	dispatchwire.PageQuery
}

// Values encodes the page. It sends the offset even when it is 0.
func (q StepTasksQuery) Values() url.Values {
	return url.Values{"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)}}
}

// StepTasks is one page of GET /api/v2/issues/{key}/step-tasks. T is StepTask, or json.RawMessage
// for a reader that passes each task on as Dispatch wrote it. Total is nil only in an answer that
// is not this list.
type StepTasks[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

// StepTask is what a reader of an issue's steps reads of one task: its name, the tasks it needs
// (nil where the plan did not record them), its planned steps and their state in that plan run,
// and the recorded runs of its steps.
type StepTask struct {
	Task    string        `json:"task"`
	Needs   *[]string     `json:"needs"`
	Planned []PlannedStep `json:"planned"`
	Steps   []StepRun     `json:"steps"`
}

// PlannedStep is one step that a task's plan names, counted from 1, with its state in that plan
// run.
type PlannedStep struct {
	Step  int    `json:"step"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// StepRun is one recorded run of a step, a retrospective or a merge, with its times and commits
// as Dispatch wrote them. EndedAt is nil while the run is active, and Answers is nil where the
// calls of each model are not known.
type StepRun struct {
	Task        *string       `json:"task"`
	Step        int           `json:"step"`
	Kind        string        `json:"kind"`
	Role        *string       `json:"role"`
	Type        *string       `json:"type"`
	Attempt     int           `json:"attempt"`
	Agent       *string       `json:"agent"`
	Model       *string       `json:"model"`
	StartedAt   *string       `json:"started_at"`
	EndedAt     *string       `json:"ended_at"`
	Result      *string       `json:"result"`
	SetModel    *string       `json:"set_model"`
	Answers     *[]StepAnswer `json:"answers"`
	Profile     *string       `json:"profile"`
	Repo        *string       `json:"repo"`
	PullRequest *int64        `json:"pull_request"`
	StartCommit *string       `json:"start_commit"`
	EndCommit   *string       `json:"end_commit"`
	FixCheck    *string       `json:"fix_check"`
	Generation  int64         `json:"generation"`
	Experiment  *string       `json:"experiment"`
	Variant     *string       `json:"variant"`
}

// StepAnswer is one model that answered during a run, as provider/model, and its count of calls.
type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}
