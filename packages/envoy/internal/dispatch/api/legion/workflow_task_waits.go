package legion

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowWaitRequest struct {
	AskID       string                      `json:"ask_id,omitempty" format:"uuid"`
	AskRevision int                         `json:"ask_revision,omitempty" minimum:"1"`
	Deadline    *time.Time                  `json:"deadline,omitempty"`
	TaskWait    *report.TaskWaitDeclaration `json:"task_wait,omitempty"`
}

func (s *Server) putTaskWait(w http.ResponseWriter, r *http.Request, request workflowWaitRequest) {
	if request.AskID != "" || request.AskRevision != 0 || request.Deadline != nil {
		s.answerWorkflowWait(w, r, workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "declare a task wait or an ask wait"))
		return
	}
	id, writer, err := s.taskWaitWriter(r)
	if err != nil {
		s.answerWorkflowWait(w, r, workflowstore.WorkflowWait{}, err)
		return
	}
	if !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		s.writeWorkerTaskWait(w, r, r.PathValue("key"), id, writer, *request.TaskWait, false)
		return
	}
	answer, err := s.writeTaskWorkflowWait(r, id, writer, report.TaskWaitEnd{TaskWaitProof: request.TaskWait.TaskWaitProof}, request.TaskWait)
	s.answerWorkflowWait(w, r, answer, err)
}

func (s *Server) taskWaitWriter(r *http.Request) (string, core.IssueWriter, error) {
	if err := s.RefuseUnseenIssueV2(r.Context(), r.PathValue("key")); err != nil {
		return "", core.IssueWriter{}, err
	}
	id, err := core.RunReportUUID("wait id", r.PathValue("id"))
	if err != nil {
		return "", core.IssueWriter{}, err
	}
	writer, err := s.RequestWriter(r, nil)
	return id, writer, err
}

func (s *Server) writeTaskWorkflowWait(r *http.Request, id string, writer core.IssueWriter, end report.TaskWaitEnd, declaration *report.TaskWaitDeclaration) (workflowstore.WorkflowWait, error) {
	ctx, issue := r.Context(), r.PathValue("key")
	tx, err := s.Begin(ctx)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := s.LockIssue(ctx, tx, issue); err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if err := authorizeTaskWait(ctx, tx, workflow, writer, end.TaskWaitProof, declaration != nil); err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	now := s.Clock().Now().UTC().Truncate(time.Microsecond)
	var wait report.TaskWait
	var changed bool
	if declaration == nil {
		wait, changed, err = workflow.EndTaskWait(ctx, tx, id, end, now)
	} else {
		if err := normalizeTaskWait(declaration, now); err != nil {
			return workflowstore.WorkflowWait{}, err
		}
		wait, changed, err = workflow.DeclareTaskWait(ctx, tx, id, *declaration, now)
	}
	if err != nil {
		return workflowstore.WorkflowWait{}, legionkit.TaskWriteError(err)
	}
	var events []model.Event
	if changed {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: end.Task}))
		if err != nil {
			return workflowstore.WorkflowWait{}, err
		}
		events = append(events, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if changed {
		s.Publish(ctx, events...)
	}
	return workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait}, nil
}

func normalizeTaskWait(declaration *report.TaskWaitDeclaration, now time.Time) error {
	declaration.WaitingOn = strings.TrimSpace(declaration.WaitingOn)
	declaration.WakeAt = declaration.WakeAt.UTC().Truncate(time.Microsecond)
	if declaration.WaitingOn == "" || declaration.WakeAt.IsZero() || declaration.WakeAt.Sub(now) > 24*time.Hour {
		return core.Errorf(apicode.InvalidAsk, "a task wait needs a reason and a deadline at most 24 hours ahead")
	}
	return nil
}

func authorizeTaskWait(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, writer core.IssueWriter, proof report.TaskWaitProof, declaring bool) error {
	attempt := workflow.Attempt(proof.Attempt)
	if attempt == nil || attempt.TaskKey != proof.Task {
		return legionkit.ErrReportMissing
	}
	var launch *workflowstore.AttemptLaunch
	for i := range attempt.Launches {
		if uint64(attempt.Launches[i].Number) == proof.Launch {
			launch = &attempt.Launches[i]
			break
		}
	}
	if launch == nil || declaring && (launch != attempt.LatestLaunch() || launch.Retired || !workflow.LaunchAllowed(attempt)) {
		return core.ErrReportStale
	}
	if proof.Session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return core.ErrReportSession
	}
	headers := http.Header{}
	headers.Set("X-Dispatch-Task-Session", proof.Session)
	headers.Set("X-Dispatch-Task-Team", proof.TeamRun)
	headers.Set("X-Dispatch-Task-Binding", proof.BindingID)
	target := core.RunReportTarget{Issue: workflow.Issue, Run: proof.Attempt}
	if err := legionkit.AuthorizeTaskLaunchSession(ctx, tx, target, int64(proof.Launch), writer, attempt, launch, true, headers); err != nil || !declaring {
		return err
	}
	teamIssue := attempt.TeamIssue
	if teamIssue == "" {
		teamIssue = workflow.Issue
	}
	return legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, int64(proof.Launch), teamIssue)
}
