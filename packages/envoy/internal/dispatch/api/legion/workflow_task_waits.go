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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
	var declared workflowstore.DeclaredTaskWait
	if declaration == nil {
		wait, changed, err = workflow.EndTaskWait(ctx, tx, id, end, now)
	} else {
		if err := normalizeTaskWait(declaration, now); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		declared, err = workflow.DeclareTaskWait(ctx, tx, id, *declaration, now)
		wait, changed = declared.Wait, declared.Changed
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
		if declaration == nil {
			s.logTaskWaitEnded(ctx, issue, wait, "", writer.Actor)
		} else {
			s.logTaskWaitDeclared(ctx, issue, declared, writer.Actor)
		}
		s.Publish(ctx, event)
	} else if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait})
}

func (s *Server) logTaskWaitDeclared(ctx context.Context, issue string, declared workflowstore.DeclaredTaskWait, actor model.Actor) {
	wait := declared.Wait
	if declared.Created {
		s.Log().InfoContext(ctx, "a native task wait was recorded", "issue", issue, "attempt", wait.Attempt, "launch", wait.Launch,
			"wait", wait.ID, "owner", wait.Session, "actor_kind", actor.Kind, "actor", actor.ID,
			"declared_at", wait.DeclaredAt, "wake_at", wait.WakeAt)
		s.logTaskWaitEnded(ctx, issue, wait, "", actor)
	}
	for _, replaced := range declared.Replaced {
		s.logTaskWaitEnded(ctx, issue, replaced, wait.ID, actor)
	}
}

func (s *Server) logTaskWaitEnded(ctx context.Context, issue string, wait report.TaskWait, replacedBy string, actor model.Actor) {
	if wait.EndedAt == nil {
		return
	}
	fields := []any{"issue", issue, "attempt", wait.Attempt, "launch", wait.Launch, "wait", wait.ID, "owner", wait.Session,
		"end_reason", string(wait.EndReason), "ended_at", *wait.EndedAt, "actor_kind", actor.Kind, "actor", actor.ID}
	if replacedBy != "" {
		fields = append(fields, "replaced_by", replacedBy)
	}
	s.Log().InfoContext(ctx, "a native task wait ended", fields...)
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
