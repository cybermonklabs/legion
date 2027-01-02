package issues

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

// TimelineRun is one run of a task as the timeline shows it.
type TimelineRun = timelineRun

// TaskState is one of an issue's own tasks as its timeline reads it for a caller.
type TaskState struct {
	Task string
	// Name is the first line of the task's text in the plan, or empty where the caller reads none.
	Name     string
	UnderWay bool
	// From is the run that makes the task under way, or nil where it is not.
	From *TimelineRun
}

// underWay is whether the task is under way, and the run that says so: the timeline knows that the
// task is not done (timelineCompletion), and a run past planning began. The run is the newest such run.
func (task timelineTask) underWay() (bool, *timelineRun) {
	if task.Done == nil || *task.Done {
		return false, nil
	}
	var from *timelineRun
	for i := range task.Runs {
		run := &task.Runs[i]
		if run.Retrospective || run.Role == "plan" || run.StartedAt == nil {
			continue
		}
		if from == nil || run.StartedAt.After(*from.StartedAt) {
			from = run
		}
	}
	return from != nil, from
}

// ReadTaskStates reads key's own tasks as the caller of r reads them in the issue's timeline
// (ReadIssueTimeline), each with its state by underWay.
func (s *Server) ReadTaskStates(r *http.Request, key string) ([]TaskState, error) {
	tie, err := s.CallerProject(r)
	if err != nil {
		return nil, err
	}
	answer := issueTimeline{IssueKey: key, Tasks: []timelineTask{}, ChildIssues: []timelineChildIssue{}, Outputs: []timelineOutput{},
		FoldedAgentSpans: []timelineAgentSpan{}}
	err = s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		var project, title, status string
		if err := tx.QueryRow(ctx, `select project_key, title, status, closed_at, transaction_timestamp() from issues where key = $1`, key).
			Scan(&project, &title, &status, &answer.ClosedAt, &answer.AsOf); err != nil {
			return err
		}
		if !core.ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		var issueDoneAt *time.Time
		if status == "done" {
			issueDoneAt = answer.ClosedAt
		}
		return answer.readFacts(legionkit.TaskDependencyContext(ctx, tie), tx, viewer, s.Deps.MergeWindowRepos, title, issueDoneAt)
	})
	if err != nil {
		return nil, core.IssueNotFoundOf(err, key)
	}
	states := make([]TaskState, 0, len(answer.Tasks))
	for _, task := range answer.Tasks {
		if task.IssueKey != "" && task.IssueKey != key {
			continue
		}
		state := TaskState{Task: task.Key}
		if task.Label != task.Key {
			state.Name = task.Label
		}
		state.UnderWay, state.From = task.underWay()
		states = append(states, state)
	}
	return states, nil
}
