package legion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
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

// waitTarget is the wait that a request names, with the writer that it proves. key and body are its
// Idempotency-Key and its body as sent, which a worker's own declaration is stored and answered under.
type waitTarget struct {
	issue, id string
	writer    func() (core.IssueWriter, error)
	key       func() (key core.ParsedRequestKey, present bool, err error)
	body      []byte
}

// waitAnswer is the answer of a write on a wait. A worker's declaration is answered with reply, the
// bytes that Dispatch keeps for its repeats, and with key, the Idempotency-Key that it echoes.
type waitAnswer struct {
	wait     workflowstore.WorkflowWait
	reply    []byte
	key      *core.ParsedRequestKey
	replayed bool
}

func (s *Server) waitTargetOf(r *http.Request) waitTarget {
	return waitTarget{
		issue: r.PathValue("key"), id: r.PathValue("id"),
		writer: func() (core.IssueWriter, error) { return s.RequestWriter(r, nil) },
		key:    func() (core.ParsedRequestKey, bool, error) { return core.RequestKeyHeader(r) },
		body:   core.V2BodyBytes(r),
	}
}

func (answer waitAnswer) echoKey(w http.ResponseWriter) {
	if answer.key != nil {
		answer.key.Echo(w)
	}
	if answer.replayed {
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	}
}

func (answer waitAnswer) body() (workflowstore.WorkflowWait, error) {
	if answer.reply == nil {
		return answer.wait, nil
	}
	var wait workflowstore.WorkflowWait
	if err := json.Unmarshal(answer.reply, &wait); err != nil {
		return wait, fmt.Errorf("read a worker wait's original reply: %w", err)
	}
	return wait, nil
}

func (s *Server) answerWait(w http.ResponseWriter, r *http.Request, answer waitAnswer, err error) {
	answer.echoKey(w)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if answer.reply == nil {
		routing.WriteJSON(w, http.StatusOK, answer.wait)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(answer.reply); err != nil {
		slog.Warn("dispatch: write task wait reply failed", "error", err)
	}
}

func (s *Server) writeTaskWorkflowWait(ctx context.Context, target waitTarget, end report.TaskWaitEnd, declaration *report.TaskWaitDeclaration) (waitAnswer, error) {
	issue := target.issue
	if err := s.RefuseUnseenIssueV2(ctx, issue); err != nil {
		return waitAnswer{}, err
	}
	id, err := core.RunReportUUID("wait id", target.id)
	if err != nil {
		return waitAnswer{}, err
	}
	target.id = id
	writer, err := target.writer()
	if err != nil {
		return waitAnswer{}, err
	}
	if declaration != nil && !writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		return s.writeWorkerTaskWait(ctx, target, writer, *declaration, false)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return waitAnswer{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := s.LockIssue(ctx, tx, issue); err != nil {
		return waitAnswer{}, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return waitAnswer{}, err
	}
	if err := authorizeTaskWait(ctx, tx, workflow, writer, end.TaskWaitProof, declaration != nil); err != nil {
		return waitAnswer{}, err
	}
	now := s.Clock().Now().UTC().Truncate(time.Microsecond)
	var wait report.TaskWait
	var changed bool
	if declaration == nil {
		wait, changed, err = workflow.EndTaskWait(ctx, tx, id, end, now)
	} else {
		if err := normalizeTaskWait(declaration, now); err != nil {
			return waitAnswer{}, err
		}
		wait, changed, err = workflow.DeclareTaskWait(ctx, tx, id, *declaration, now)
	}
	if err != nil {
		return waitAnswer{}, legionkit.TaskWriteError(err)
	}
	if changed {
		event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: end.Task}))
		if err != nil {
			return waitAnswer{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return waitAnswer{}, err
		}
		s.Publish(ctx, event)
	} else if err := tx.Commit(ctx); err != nil {
		return waitAnswer{}, err
	}
	return waitAnswer{wait: workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait}}, nil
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
