package issues

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	errOtherSessionsTask = core.Errorf(apicode.RunReportForbidden, "a session reads its own task alone, and the credential proves another session")
	errNoTaskReady       = core.Errorf(apicode.NoTaskReady, "no task is ready for this session")
	errNoLaunchName      = core.Errorf(apicode.RunReportInput, "reported must be <attempt>:<launch>, with the launch's number from 1")
	launchName           = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}:[1-9][0-9]*$`)
)

type agentTaskQuery struct {
	Reported []string `query:"reported"`
}

type taskLaunchTaken struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Attempt string `json:"attempt"`
	Launch  int64  `json:"launch"`
}

func (s *Server) readAgentTask(w http.ResponseWriter, r *http.Request) {
	if !core.DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, s.readAgentTask)
		return
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	task, taken, err := s.agentTask(r, writer)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
	case taken != nil:
		core.WriteBody(w, r, apicode.TaskLaunchTaken, 0, func(name string) any {
			return taskLaunchTaken{Code: name, Error: whyTaken(taken), Attempt: taken.Attempt, Launch: taken.Number}
		})
	default:
		routing.WriteJSON(w, http.StatusOK, task)
	}
}

func (s *Server) agentTask(r *http.Request, writer core.IssueWriter) (task report.AgentTask, taken *workflowstore.SessionTaskLaunch, err error) {
	session := r.PathValue("session_id")
	if writer.Caller.ID != session {
		return task, nil, errOtherSessionsTask
	}
	reported := core.V2Query[agentTaskQuery](r).Reported
	if slices.ContainsFunc(reported, func(launch string) bool { return !launchName.MatchString(launch) }) {
		return task, nil, errNoLaunchName
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return task, nil, err
	}
	launches, err := workflowstore.SessionTaskLaunches(r.Context(), pool, session)
	if err != nil {
		return task, nil, err
	}
	waits := false
	var refusedKey error
	var newest *workflowstore.SessionTaskLaunch
	for i := range launches {
		launch := &launches[i]
		if sees, err := s.ReadsRow(r.Context(), routing.ProjectPathIssue, core.StepPath{"key": launch.Issue}); err != nil {
			return task, nil, err
		} else if !sees {
			continue
		}
		if err := core.AuthorizeTaskWorkerKey(writer, launch.WorkerKey); err != nil {
			refusedKey = err
			continue
		}
		if newest == nil || launch.BoundAt != nil && (newest.BoundAt == nil || launch.BoundAt.After(*newest.BoundAt)) {
			newest = launch
		}
		launch.Reported = launch.Reported || slices.Contains(reported, fmt.Sprintf("%s:%d", launch.Attempt, launch.Number))
		if launch.Retired || launch.Reported {
			continue
		}
		answer, _, err := s.commitRunReport(runReportWrite{RunReportTarget: core.RunReportTarget{Issue: launch.Issue, Run: launch.Attempt}, request: r, writer: writer},
			false, func(write *runReportWrite) (any, error) { return readLaunchTask(write, launch) })
		switch {
		case err == nil:
			return answer.(report.AgentTask), nil, nil
		case errors.Is(err, errNoTaskReady):
			waits = true
		case !errors.Is(err, core.ErrReportStale) && !errors.Is(err, legionkit.ErrReportMissing):
			return task, nil, err
		}
	}
	if newest == nil && refusedKey != nil {
		return task, nil, refusedKey
	}
	if waits || newest == nil || newest.Reported {
		return task, nil, errNoTaskReady
	}
	return task, newest, nil
}

// readLaunchTask gives the task of a launch to its worker and records the first read. It refuses a launch that may not
// work on its task with core.ErrReportStale, and one whose text or inputs are not ready with errNoTaskReady.
func readLaunchTask(write *runReportWrite, launch *workflowstore.SessionTaskLaunch) (any, error) {
	ctx := legionkit.TaskDependencyContext(write.request.Context(), write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	attempt := workflow.Attempt(write.Run)
	if attempt == nil {
		return nil, legionkit.ErrReportMissing
	}
	stored, err := workflowstore.ReadTaskLaunch(ctx, write.tx, write.Issue, write.Run, launch.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, legionkit.ErrReportMissing
	}
	if err != nil {
		return nil, err
	}
	if err := authorizeBoundWorker(write.writer, write.executingProject(), stored.WorkerKey); err != nil {
		return nil, err
	}
	ready, err := authorizeCurrentTaskLaunch(ctx, write.tx, workflow, write.RunReportTarget, launch.Number, attempt.TaskKey, write.writer, http.Header{})
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, errNoTaskReady
	}
	text, readAt, err := workflowstore.RecordTaskTextRead(ctx, write.tx, write.Issue, write.Run, launch.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoTaskReady
	}
	return report.AgentTask{Issue: launch.Issue, TaskKey: attempt.TaskKey, Attempt: launch.Attempt, Launch: uint64(launch.Number),
		BindingID: launch.BindingID, TeamRun: attempt.TeamRun, Text: text, ReadAt: readAt}, err
}

func whyTaken(launch *workflowstore.SessionTaskLaunch) string {
	if launch.Retired {
		return "the task was taken from this session: Legion ended this start of its agent"
	}
	return "the task was taken from this session: it was stopped, changed, released or given to another agent"
}
