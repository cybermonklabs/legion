package legion

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type workflowWaitRequest struct {
	AskID       string                      `json:"ask_id,omitempty" format:"uuid"`
	AskRevision int                         `json:"ask_revision,omitempty" minimum:"1"`
	Deadline    *time.Time                  `json:"deadline,omitempty"`
	TaskWait    *report.TaskWaitDeclaration `json:"task_wait,omitempty"`
}

func (s *Server) writeTaskWorkflowWait(w http.ResponseWriter, r *http.Request, end report.TaskWaitEnd, declaration *report.TaskWaitDeclaration) {
	issue := r.PathValue("key")
	if !s.RequireIssueV2(w, r, issue) {
		return
	}
	id, err := core.RunReportUUID("wait id", r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if declaration != nil && !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		s.writeWorkerTaskWait(w, r, issue, id, writer, *declaration, false)
		return
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err := s.LockIssue(ctx, tx, issue); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := authorizeTaskWait(ctx, tx, workflow, writer, end.TaskWaitProof, declaration != nil); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	now := s.Clock().Now().UTC().Truncate(time.Microsecond)
	var wait report.TaskWait
	var changed bool
	if declaration == nil {
		wait, changed, err = workflow.EndTaskWait(ctx, tx, id, end, now)
	} else {
		if err := normalizeTaskWait(declaration, now); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		wait, changed, err = workflow.DeclareTaskWait(ctx, tx, id, *declaration, now)
	}
	if err != nil {
		s.WriteHandlerError(w, r, legionkit.TaskWriteError(err))
		return
	}
	if changed {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: end.Task}))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(ctx, event)
	} else if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait})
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
