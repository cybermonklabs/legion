package legion

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	writer := func() (core.IssueWriter, error) {
		writer, _, err := s.ResolveRequestWriter(r, nil)
		return writer, err
	}
	return core.KeyedRoute{Unkeyed: true, ReplayBeforeClaim: s.replayWorkerTaskWait},
		workerDeclares(core.V2Body[workflowWaitRequest](r).TaskWait, writer)
}

func workerDeclares(declaration *report.TaskWaitDeclaration, writer func() (core.IssueWriter, error)) bool {
	if declaration == nil {
		return false
	}
	caller, err := writer()
	return err != nil || !caller.ProvesProjectDaemon(caller.CallerProject.Key())
}

func (s *Server) keepsWorkerTaskWait(r *http.Request, _, key string) (bool, error) {
	return s.keepsWorkerWaitReply(r.Context(), r.PathValue("key"), r.PathValue("id"), key)
}

func (s *Server) keepsWorkerWaitReply(ctx context.Context, issue, wait, key string) (bool, error) {
	id, err := core.RunReportUUID("wait id", wait)
	if err != nil || id != key {
		return false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var kept bool
	err = pool.QueryRow(ctx, `select exists (select from workflow_task_waits
		where issue_key = $1 and id = $2::uuid and worker_reply is not null)`, issue, id).Scan(&kept)
	if err != nil {
		return false, fmt.Errorf("look up a worker wait's original reply: %w", err)
	}
	return kept, nil
}

func (s *Server) replayWorkerTaskWait(w http.ResponseWriter, r *http.Request, _, id, _ string) bool {
	answer, err := s.repeatWorkerTaskWait(r.Context(), s.waitTargetOf(r), id, *core.V2Body[workflowWaitRequest](r).TaskWait)
	if err == nil && answer.reply == nil {
		return false
	}
	s.answerWait(w, r, answer, err)
	return true
}

func (s *Server) repeatWorkerTaskWait(ctx context.Context, target waitTarget, id string, declaration report.TaskWaitDeclaration) (waitAnswer, error) {
	writer, err := target.writer()
	if err != nil {
		return waitAnswer{}, err
	}
	target.id = id
	return s.writeWorkerTaskWait(ctx, target, writer, declaration, true)
}

func (s *Server) authorizeWorkerWaitKey(w http.ResponseWriter, r *http.Request) bool {
	err := refuseWorkerWaitInvocation(r.Header, func() bool {
		_, worker := s.workerTaskWaitKeyed(r)
		return worker
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

func refuseWorkerWaitInvocation(headers http.Header, worker func() bool) error {
	if len(headers.Values(contracts.DispatchInvocationIDHeader)) == 0 && len(headers.Values(contracts.DispatchInvocationDigestHeader)) == 0 || !worker() {
		return nil
	}
	return core.Errorf(apicode.RunReportInput, "a worker task wait uses its own wait id without invocation headers")
}

func (s *Server) authorizeWorkerWaitBeforeRun(w http.ResponseWriter, r *http.Request) bool {
	err := s.checkWorkerWaitBeforeRun(r.Context(), s.waitTargetOf(r), core.V2Body[workflowWaitRequest](r).TaskWait)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
	}
	return err == nil
}

func (s *Server) checkWorkerWaitBeforeRun(ctx context.Context, target waitTarget, declaration *report.TaskWaitDeclaration) error {
	if declaration == nil {
		return nil
	}
	writer, err := target.writer()
	if err != nil {
		return err
	}
	if writer.ProvesProjectDaemon(writer.CallerProject.Key()) {
		return nil
	}
	proof := declaration.TaskWaitProof
	if proof.Session == "" || core.WorkflowPeopleSession(writer.Caller) != proof.Session {
		return core.ErrReportSession
	}
	number, err := workerWaitLaunchNumber(proof)
	if err != nil {
		return err
	}
	ctx = legionkit.TaskDependencyContext(ctx, writer.CallerProject)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	if err := core.TaskSourceScope(ctx, pool, writer, target.issue); err != nil {
		return err
	}
	task, project, teamRun, err := workflowstore.ReadTaskWaitAttemptIdentity(ctx, pool, target.issue, proof.Attempt)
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
	return verifyWorkerWaitLaunch(ctx, pool, target.issue, proof, number, project, writer)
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

// writeWorkerTaskWait answers a declaration that the worker's launch already made with the bytes of its
// first answer. With replayOnly it writes nothing, and its answer has no reply where there is none.
func (s *Server) writeWorkerTaskWait(ctx context.Context, target waitTarget, writer core.IssueWriter, declaration report.TaskWaitDeclaration, replayOnly bool) (waitAnswer, error) {
	if declaration.Session == "" || core.WorkflowPeopleSession(writer.Caller) != declaration.Session {
		return waitAnswer{}, core.ErrReportSession
	}
	key, present, err := target.key()
	if err != nil {
		return waitAnswer{}, err
	}
	if !present || key.Logical != target.id {
		return waitAnswer{}, core.Errorf(apicode.RunReportInput, "a worker task wait requires its wait id in Idempotency-Key")
	}
	reply, event, err := s.declareWorkerTaskWait(ctx, target, writer, declaration, replayOnly)
	if err != nil {
		var refusal *apicode.Refused
		if errors.As(err, &refusal) && (refusal.Code == apicode.RunReportConflict || refusal.Code == apicode.InvalidAsk) {
			return waitAnswer{key: &key}, err
		}
		return waitAnswer{}, err
	}
	if reply == nil {
		return waitAnswer{}, nil
	}
	if event != nil {
		s.Publish(ctx, *event)
	}
	return waitAnswer{reply: reply, key: &key, replayed: event == nil}, nil
}

func (s *Server) declareWorkerTaskWait(requestCtx context.Context, target waitTarget, writer core.IssueWriter, declaration report.TaskWaitDeclaration, replayOnly bool) ([]byte, *model.Event, error) {
	issue, id := target.issue, target.id
	proof := declaration.TaskWaitProof
	number, err := workerWaitLaunchNumber(proof)
	if err != nil {
		return nil, nil, err
	}
	ctx := legionkit.TaskDependencyContext(requestCtx, writer.CallerProject)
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
	digest := sha256.Sum256(target.body)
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
	run := core.RunReportTarget{Issue: issue, Run: proof.Attempt}
	if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, run, number, cmp.Or(teamIssue, issue)); err != nil {
		return nil, nil, err
	}
	now := s.Clock().Now().UTC().Truncate(time.Microsecond)
	if err := normalizeTaskWait(&declaration, now); err != nil {
		return nil, nil, err
	}
	if !declaration.WakeAt.After(now) {
		return nil, nil, core.Errorf(apicode.RunReportConflict, "the deadline of this task wait has passed")
	}
	wait, changed, err := workflow.DeclareTaskWait(ctx, tx, id, declaration, now)
	if err != nil {
		return nil, nil, legionkit.TaskWriteError(err)
	}
	if !changed {
		return nil, nil, core.ErrReportStale
	}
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
	return reply, &event, tx.Commit(ctx)
}
