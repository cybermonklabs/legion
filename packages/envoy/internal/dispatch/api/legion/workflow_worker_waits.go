package legion

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) workerTaskWaitKeyed(r *http.Request) (core.KeyedRoute, bool) {
	if core.V2Body[workflowWaitRequest](r).TaskWait == nil {
		return core.KeyedRoute{}, false
	}
	writer, _, err := s.ResolveRequestWriter(r, nil)
	return core.KeyedRoute{Unkeyed: true, ReplayBeforeClaim: s.replayWorkerTaskWait}, err != nil || !writer.ProvesProjectDaemon(writer.CallerProject.Key())
}

func (s *Server) keepsWorkerTaskWait(r *http.Request, _, key string) (bool, error) {
	id, err := core.RunReportUUID("wait id", r.PathValue("id"))
	if err != nil || id != key {
		return false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var kept bool
	err = pool.QueryRow(r.Context(), `select exists (select from workflow_task_waits
		where issue_key = $1 and id = $2::uuid and worker_reply is not null)`, r.PathValue("key"), id).Scan(&kept)
	if err != nil {
		return false, fmt.Errorf("look up a worker wait's original reply: %w", err)
	}
	return kept, nil
}

func (s *Server) replayWorkerTaskWait(w http.ResponseWriter, r *http.Request, _, id, _ string) bool {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return true
	}
	return s.writeWorkerTaskWait(w, r, r.PathValue("key"), id, writer, *core.V2Body[workflowWaitRequest](r).TaskWait, true)
}

func (s *Server) authorizeWorkerWaitKey(w http.ResponseWriter, r *http.Request) bool {
	if len(r.Header.Values(contracts.DispatchInvocationIDHeader)) == 0 && len(r.Header.Values(contracts.DispatchInvocationDigestHeader)) == 0 {
		return true
	}
	if _, workerWait := s.workerTaskWaitKeyed(r); !workerWait {
		return true
	}
	s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportInput, "a worker task wait uses its own wait id without invocation headers"))
	return false
}

func (s *Server) authorizeWorkerWaitBeforeRun(w http.ResponseWriter, r *http.Request) bool {
	declaration := core.V2Body[workflowWaitRequest](r).TaskWait
	if declaration == nil {
		return true
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return false
	}
	if writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		return true
	}
	if err := s.checkWorkerWaitKeyBeforeRun(r, writer, declaration.TaskWaitProof); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) checkWorkerWaitKeyBeforeRun(r *http.Request, writer core.IssueWriter, proof report.TaskWaitProof) error {
	if proof.Session == "" || core.WorkflowPeopleSession(writer.Caller) != proof.Session {
		return core.ErrReportSession
	}
	number, err := workerWaitLaunchNumber(proof)
	if err != nil {
		return err
	}
	issue := r.PathValue("key")
	ctx := legionkit.TaskDependencyContext(r.Context(), writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	if err := core.TaskSourceScope(ctx, pool, writer, issue); err != nil {
		return err
	}
	task, project, teamRun, err := workflowstore.ReadTaskWaitAttemptIdentity(ctx, pool, issue, proof.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return legionkit.ErrReportMissing
	}
	if err != nil {
		return err
	}
	if task != proof.Task {
		return legionkit.ErrReportMissing
	}
	if !writer.CallerProject.Is(project) || teamRun != proof.TeamRun {
		return core.ErrReportSession
	}
	return verifyWorkerWaitLaunch(ctx, pool, issue, proof, number, project, writer)
}

func workerWaitLaunchNumber(proof report.TaskWaitProof) (int64, error) {
	if proof.Launch == 0 || proof.Launch > math.MaxInt64 {
		return 0, core.Errorf(apicode.RunReportInput, "launch must be a positive integer")
	}
	if _, err := core.RunReportUUID("attempt", proof.Attempt); err != nil {
		return 0, err
	}
	return int64(proof.Launch), nil
}

func verifyWorkerWaitLaunch(ctx context.Context, q store.Queryer, issue string, proof report.TaskWaitProof, number int64, project string, writer core.IssueWriter) error {
	launch, err := workflowstore.ReadRunLaunch(ctx, q, issue, proof.Attempt, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return legionkit.ErrReportMissing
	}
	if err != nil {
		return err
	}
	if launch.BindingID != proof.BindingID || launch.WorkerKey == nil {
		return core.ErrReportSession
	}
	return core.AuthorizeTaskWorker(writer, project, launch.Session, launch.WorkerKey)
}

func (s *Server) writeWorkerTaskWait(w http.ResponseWriter, r *http.Request, issue, id string, writer core.IssueWriter, declaration report.TaskWaitDeclaration, replayOnly bool) bool {
	if declaration.Session == "" || core.WorkflowPeopleSession(writer.Caller) != declaration.Session {
		s.WriteHandlerError(w, r, core.ErrReportSession)
		return true
	}
	key, present, err := core.RequestKeyHeader(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if !present || key.Logical != id {
		s.WriteHandlerError(w, r, core.Errorf(apicode.RunReportInput, "a worker task wait requires its wait id in Idempotency-Key"))
		return true
	}
	reply, event, err := s.declareWorkerTaskWait(r, issue, id, writer, declaration, replayOnly)
	if err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && (refusal.Code == apicode.RunReportConflict || refusal.Code == apicode.InvalidAsk) {
			key.Echo(w)
		}
		s.WriteHandlerError(w, r, err)
		return true
	}
	if reply == nil {
		return false
	}
	key.Echo(w)
	if event == nil {
		w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	} else {
		s.Publish(r.Context(), *event)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(reply); err != nil {
		slog.Warn("dispatch: write task wait reply failed", "error", err)
	}
	return true
}

func (s *Server) declareWorkerTaskWait(r *http.Request, issue, id string, writer core.IssueWriter, declaration report.TaskWaitDeclaration, replayOnly bool) ([]byte, *model.Event, error) {
	proof := declaration.TaskWaitProof
	number, err := workerWaitLaunchNumber(proof)
	if err != nil {
		return nil, nil, err
	}
	ctx := legionkit.TaskDependencyContext(r.Context(), writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, nil, err
	}
	_, teamIssue, err := core.TaskRunAuthority(ctx, pool, issue, proof.Attempt)
	if err != nil {
		return nil, nil, err
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwners(ctx, tx, legionkit.TaskTakeOwners(issue, teamIssue)...)
	})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if err := core.TaskSourceScope(ctx, tx, writer, issue); err != nil {
		return nil, nil, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	attempt := workflow.Attempt(proof.Attempt)
	if attempt == nil || attempt.TaskKey != proof.Task {
		return nil, nil, legionkit.ErrReportMissing
	}
	if attempt.TeamIssue != teamIssue || !writer.CallerProject.Is(attempt.TeamProject) || attempt.TeamRun != proof.TeamRun {
		return nil, nil, core.ErrReportSession
	}
	if err := verifyWorkerWaitLaunch(ctx, tx, issue, proof, number, attempt.TeamProject, writer); err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(core.V2BodyBytes(r))
	reply, err := workflowstore.WorkerTaskWaitReply(ctx, tx, issue, id, proof, digest[:])
	if err != nil {
		return nil, nil, legionkit.TaskWriteError(err)
	}
	if reply != nil || replayOnly {
		return reply, nil, tx.Commit(ctx)
	}
	latest := attempt.LatestLaunch()
	if latest == nil || latest.Number != number || latest.Retired || latest.EndedAt != nil ||
		latest.ScopeEndedAt != nil || attempt.Report != nil || !workflow.LaunchAllowed(attempt) {
		return nil, nil, core.ErrReportStale
	}
	if err := legionkit.RequireCurrentTaskLaunchTeam(ctx, tx, workflow, attempt); err != nil {
		return nil, nil, err
	}
	target := core.RunReportTarget{Issue: issue, Run: proof.Attempt}
	if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, target, number, cmp.Or(teamIssue, issue)); err != nil {
		return nil, nil, err
	}
	now := s.Clock().Now().UTC().Truncate(time.Microsecond)
	if err := normalizeTaskWait(&declaration, now); err != nil {
		return nil, nil, err
	}
	if !declaration.WakeAt.After(now) {
		return nil, nil, core.Errorf(apicode.RunReportConflict, "the deadline of this task wait has passed")
	}
	declared, err := workflow.DeclareTaskWait(ctx, tx, id, declaration, now)
	if err != nil {
		return nil, nil, legionkit.TaskWriteError(err)
	}
	if !declared.Changed {
		return nil, nil, core.ErrReportStale
	}
	wait := declared.Wait
	reply, err = json.Marshal(workflowstore.WorkflowWait{ID: id, Current: wait.Current, TaskWait: &wait})
	if err != nil {
		return nil, nil, err
	}
	reply = append(reply, '\n')
	if err := workflowstore.KeepWorkerTaskWaitReply(ctx, tx, issue, id, digest[:], reply); err != nil {
		return nil, nil, legionkit.TaskWriteError(err)
	}
	event, err := s.Deps.Events.Append(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(writer.Actor), writer.Actor, report.TaskChanged{Task: proof.Task}))
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	s.logTaskWaitDeclared(ctx, issue, declared, writer.Actor)
	return reply, &event, nil
}
