package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/runs"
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

// agentTask is the task of session, and records the first read of its text. reported names the launches whose reports are
// on their way.
func (s *Server) agentTask(ctx context.Context, writer core.IssueWriter, session string, reported []string) (task report.AgentTask, err error) {
	if writer.Caller.ID != session {
		return task, errOtherSessionsTask
	}
	if slices.ContainsFunc(reported, func(launch string) bool { return !launchName.MatchString(launch) }) {
		return task, errNoLaunchName
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return task, err
	}
	launches, err := workflowstore.SessionTaskLaunches(ctx, pool, session)
	if err != nil {
		return task, err
	}
	waits := false
	var refused error
	var newest *workflowstore.SessionTaskLaunch
	for i := range launches {
		launch := &launches[i]
		if sees, err := s.ReadsRow(ctx, routing.ProjectPathIssue, core.StepPath{"key": launch.Issue}); err != nil {
			return task, err
		} else if !sees {
			continue
		}
		if err := core.AuthorizeTaskWorker(writer, launch.TeamProject, session, launch.WorkerKey); err != nil {
			refused = err
			continue
		}
		if newest == nil || launch.BoundAt != nil && (newest.BoundAt == nil || launch.BoundAt.After(*newest.BoundAt)) {
			newest = launch
		}
		launch.Reported = launch.Reported || slices.Contains(reported, fmt.Sprintf("%s:%d", launch.Attempt, launch.Number))
		if launch.Retired || launch.Reported {
			continue
		}
		answer, _, err := s.commitRunReport(runReportWrite{RunReportTarget: core.RunReportTarget{Issue: launch.Issue, Run: launch.Attempt}, ctx: ctx, writer: writer},
			false, func(write *runReportWrite) (any, error) { return readLaunchTask(write, launch) })
		switch {
		case err == nil:
			return answer.(report.AgentTask), nil
		case errors.Is(err, errNoTaskReady):
			waits = true
		case !errors.Is(err, core.ErrReportStale) && !errors.Is(err, legionkit.ErrReportMissing):
			return task, err
		}
	}
	if newest == nil && refused != nil {
		return task, refused
	}
	if waits || newest == nil || newest.Reported {
		return task, errNoTaskReady
	}
	message := whyTaken(newest)
	return task, apicode.RefuseWithBody(apicode.TaskLaunchTaken, message, func(name string) any {
		return runs.TaskLaunchTaken{Code: name, Error: message, Attempt: newest.Attempt, Launch: newest.Number}
	})
}

// readLaunchTask gives the task of a launch to its worker and records the first read. It refuses a launch that may not
// work on its task with core.ErrReportStale, and one whose text or inputs are not ready with errNoTaskReady.
func readLaunchTask(write *runReportWrite, launch *workflowstore.SessionTaskLaunch) (any, error) {
	ctx := legionkit.TaskDependencyContext(write.ctx, write.writer.CallerProject)
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
	if err != nil {
		return nil, err
	}
	attempt := workflow.Attempt(write.Run)
	if attempt == nil {
		return nil, legionkit.ErrReportMissing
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
