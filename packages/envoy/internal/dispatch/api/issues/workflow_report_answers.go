package issues

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchops/runs"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type runReportRefusal struct {
	code    apicode.Code
	message string
}

func IsReportRefusalKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_refusal_key"
}

func IsReportAcceptanceKey(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "workflow_run_report_acceptance_key"
}

func (write *runReportWrite) keepRefusal(launch int64, decision error) (any, error) {
	ctx := write.ctx
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	var refusal *apicode.Refused
	if !keyed || !errors.As(decision, &refusal) {
		return nil, decision
	}
	code, status, _, _ := apirefusal.RenderCode(core.RefusalFormOf(ctx), refusal.Code, 0)
	if status != http.StatusConflict && refusal.Code != apicode.RunReportInput && refusal.Code != apicode.RunReportMissing &&
		refusal.Code != apicode.DecisionBlockInBody && refusal.Code != apicode.CapExceeded {
		return nil, decision
	}
	digest, err := write.submitted.digest()
	if err != nil {
		return nil, err
	}
	if err := store.AsOwner(ctx, write.tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) error {
		held, err := store.ExecLockWaitTag(ctx, tx, `
			select request_digest from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
			for update
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		if err != nil {
			return fmt.Errorf("lock the refused report's request key: %w", err)
		}
		if held.RowsAffected() != 1 {
			return core.ErrRequestKeyTakenOver
		}
		tag, err := tx.Exec(ctx, `
			insert into workflow_run_report_refusals
				(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest)
			select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10, $12
			from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null
		`, claim.Login, claim.Key, claim.Attempt, write.Issue, write.Run, launch, write.writer.Caller.ID, status, code, refusal.Message, claim.CreatedAt, digest)
		if err != nil {
			return fmt.Errorf("keep the refused report answer: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return core.ErrRequestKeyTakenOver
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if write.directTask {
		if err := write.keepReportNotice(claim, launch, digest, false, code, refusal.Message, &write.at); err != nil {
			return nil, err
		}
	}
	if _, err := write.tx.Exec(ctx, `update workflow_run_report_notices set settled_at = $3
		where key_owner = $1 and request_key = $2 and pending and settled_at is null`, claim.Login, claim.Key, write.at); err != nil {
		return nil, err
	}
	return runReportRefusal{code: refusal.Code, message: refusal.Message}, nil
}

func (write *runReportWrite) keepAcceptance(receipt report.Receipt) error {
	ctx := write.ctx
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return core.ErrRequestKeyTakenOver
	}
	answer, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode the accepted report answer: %w", err)
	}
	digest, err := write.submitted.digest()
	if err != nil {
		return err
	}
	var tag pgconn.CommandTag
	if err := store.AsOwner(ctx, write.tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, `
			insert into workflow_run_report_acceptances
				(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
			select login, idempotency_key, request_digest, $4, $5, $6, $8
			from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null
		`, claim.Login, claim.Key, claim.Attempt, write.writer.Caller.ID, receipt.ID, answer, claim.CreatedAt, digest)
		return err
	}); err != nil {
		return fmt.Errorf("keep the accepted report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return core.ErrRequestKeyTakenOver
	}
	afterReceipt, err := reportPredecessor(write.submitted.Submission)
	if err != nil {
		return err
	}
	_, err = write.tx.Exec(ctx, `update workflow_run_report_notices set settled_at = $5
		where issue_key = $1 and run_id = $2::uuid and launch = $3 and after_receipt is not distinct from nullif($4, '')::uuid
			and pending and settled_at is null`, write.Issue, write.Run, receipt.Launch, afterReceipt, write.at)
	return err
}

func (s *Server) keepsRunReportDecision(r *http.Request, owner, key string) (bool, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var held bool
	err = pool.QueryRow(r.Context(), `select
		exists (select from workflow_run_report_refusals where key_owner = $1 and request_key = $2) or
		exists (select from workflow_run_report_acceptances where key_owner = $1 and request_key = $2)`, owner, key).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("look up a report's original decision: %w", err)
	}
	return held, nil
}

func (s *Server) replayRunReportDecision(w http.ResponseWriter, r *http.Request, owner, key, digest string) bool {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	var target core.RunReportTarget
	var launch uint64
	var submitter, keptDigest, receipt string
	var originalReply, keptSubmissionDigest []byte
	var refusalStatus int
	var refusalBody apirefusal.ErrorBody
	err = pool.QueryRow(r.Context(), `select issue_key, run_id, launch, submitter_session, request_digest, status, code, reason, receipt, reply, submission_digest
		from (
			select issue_key, run_id::text, launch, submitter_session, request_digest, status, code, reason,
				'' as receipt, null::bytea as reply, submission_digest, false as pending
			from workflow_run_report_refusals where key_owner = $1 and request_key = $2
			union all
			select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
				accepted.request_digest, 0, '', '', receipt.id::text, accepted.original_reply, accepted.submission_digest, false
			from workflow_run_report_acceptances accepted
			join workflow_run_reports receipt on receipt.id = accepted.receipt_id
			where accepted.key_owner = $1 and accepted.request_key = $2
			union all
			select issue_key, run_id::text, launch, submitter_session, '', 0, '', '', '', null::bytea, submission_digest, true
			from workflow_run_report_notices where key_owner = $1 and request_key = $2 and pending
		) original order by pending limit 1`, owner, key).Scan(&target.Issue, &target.Run, &launch, &submitter, &keptDigest,
		&refusalStatus, &refusalBody.Code, &refusalBody.Error, &receipt, &originalReply, &keptSubmissionDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	requested, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return true
	}
	submitted := decodedSubmission(r)
	if writer.Caller.ID != submitter {
		s.WriteHandlerError(w, r, core.ErrReportSession)
		return true
	}
	sameSubmission := digest == keptDigest
	if !sameSubmission && len(keptSubmissionDigest) != 0 {
		submissionDigest, err := submitted.digest()
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
		sameSubmission = subtle.ConstantTimeCompare(submissionDigest, keptSubmissionDigest) == 1
	}
	if requested != target || submitted.Launch != launch || !sameSubmission {
		if sent, _, err := core.RequestKeyHeader(r); err == nil {
			sent.Echo(w)
		}
		s.WriteHandlerError(w, r, core.Errorf(apicode.KeyReused, "this report key holds a different request: send the changed request under a new key"))
		return true
	}
	if receipt == "" && refusalStatus == 0 {
		return false
	}
	if sent, _, err := core.RequestKeyHeader(r); err == nil {
		sent.Echo(w)
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if receipt != "" {
		s.replayRunReport(w, r, core.RunReportRecovery{Receipt: receipt}, originalReply)
		return true
	}
	code, _ := apicode.ByName(refusalBody.Code)
	core.WriteError(w, r, code, refusalBody.Error)
	return true
}

func originalRunReportAnswer(ctx context.Context, tx pgx.Tx, receipt report.Receipt) (report.Receipt, error) {
	var stored []byte
	err := tx.QueryRow(ctx, `
		select original_reply from workflow_run_report_acceptances
		where receipt_id = $1
		order by (convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted') desc nulls last
		limit 1
	`, receipt.ID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		if receipt.Status != report.Historical {
			receipt.Status, receipt.Reason = report.Accepted, ""
		}
		return receipt, nil
	}
	if err != nil {
		return report.Receipt{}, fmt.Errorf("read the original report answer: %w", err)
	}
	if len(stored) == 0 {
		return report.Receipt{}, errors.New("the receipt has no original report answer")
	}
	var answer report.Receipt
	if err := json.Unmarshal(stored, &answer); err != nil {
		return report.Receipt{}, fmt.Errorf("decode the original report answer: %w", err)
	}
	return answer, nil
}

func (s *Server) getRunReport(w http.ResponseWriter, r *http.Request) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, err := s.readRunReport(r.Context(), writer, target, legionkit.ErrReportMissing, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) replayRunReport(w http.ResponseWriter, r *http.Request, point core.RunReportRecovery, stored []byte) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetNaming(r, point.Receipt)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.replayedRunReport(r.Context(), writer, target, decodedSubmission(r), point.Answer, stored)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

// replayedRunReport is the original answer to submitted, which a repeat of it gets while its caller may still send it.
// answer is the one that the key's recovery point holds, and stored the one that the key keeps.
func (s *Server) replayedRunReport(ctx context.Context, writer core.IssueWriter, target core.RunReportTarget, submitted *submittedReport, answer *report.Receipt, stored []byte) (report.Receipt, error) {
	if answer == nil && len(stored) != 0 {
		answer = &report.Receipt{}
		if err := json.Unmarshal(stored, answer); err != nil {
			return report.Receipt{}, fmt.Errorf("read the original report answer: %w", err)
		}
	}
	if _, err := s.runReport(ctx, writer, target, legionkit.ErrReportMissing, func(pool *store.Pool, project string, receipt report.Receipt) error {
		return checkReportReplayBinding(ctx, pool, writer, project, receipt, submitted)
	}); err != nil {
		return report.Receipt{}, err
	}
	if answer == nil {
		return report.Receipt{}, errors.New("the request key has no original report answer")
	}
	return *answer, nil
}

func (s *Server) readRunReport(ctx context.Context, writer core.IssueWriter, target core.RunReportTarget, missing error, trees bool) (runs.ReceiptWithTrees, error) {
	receipt, err := s.runReport(ctx, writer, target, missing, func(pool *store.Pool, project string, receipt report.Receipt) error {
		if writer.ProvesProjectDaemon(project) {
			return nil
		}
		return authorizeReportReader(ctx, pool, writer, project, receipt)
	})
	if err != nil {
		return runs.ReceiptWithTrees{}, err
	}
	read := runs.ReceiptWithTrees{Receipt: receipt}
	reader := s.ReadDisplayTrees(ctx, trees)
	documentkit.ShapeHandoffBody(reader, read.Body, &read.FieldTrees)
	reader.Resolve()
	return read, nil
}

// runReport is the report that target names, or the newest of its run where target names no receipt, for a caller whom
// authorize admits to it. missing is the refusal of one that is not there.
func (s *Server) runReport(ctx context.Context, writer core.IssueWriter, target core.RunReportTarget, missing error,
	authorize func(pool *store.Pool, project string, receipt report.Receipt) error) (report.Receipt, error) {
	if access.HidesIssue(ctx, target.Issue) {
		return report.Receipt{}, core.Errorf(apicode.IssueNotFound, "issue not found")
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return report.Receipt{}, err
	}
	project, err := readRunReportAccess(ctx, pool, writer, target)
	if err != nil {
		return report.Receipt{}, err
	}
	var receipt report.Receipt
	if target.Receipt == "" {
		receipt, err = workflowstore.LatestRunReport(ctx, pool, target.Issue, target.Run)
	} else {
		receipt, err = workflowstore.ReadRunReport(ctx, pool, target.Issue, target.Run, target.Receipt)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = missingReport(ctx, writer, project, missing)
	}
	if err == nil {
		err = authorize(pool, project, receipt)
	}
	return receipt, err
}

func authorizeReportReader(ctx context.Context, pool *store.Pool, writer core.IssueWriter, project string, receipt report.Receipt) error {
	if writer.Caller.ID != receipt.Session {
		return core.ErrReportSession
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, pool, receipt.Issue, receipt.Run, int64(receipt.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return legionkit.ErrReportMissing
	}
	if err != nil {
		return err
	}
	return core.AuthorizeTaskWorker(writer, project, receipt.Session, launch.WorkerKey)
}

func checkReportReplayBinding(ctx context.Context, pool *store.Pool, writer core.IssueWriter, project string, receipt report.Receipt, input *submittedReport) error {
	binding, err := core.RunReportUUID("binding_id", input.BindingID)
	if err != nil {
		return err
	}
	launch, err := workflowstore.ReadRunLaunch(ctx, pool, receipt.Issue, receipt.Run, int64(receipt.Launch))
	if errors.Is(err, pgx.ErrNoRows) {
		return legionkit.ErrReportMissing
	}
	if err != nil {
		return err
	}
	if !launch.DurableReports {
		return errReportWriteRoute
	}
	if input.Launch != receipt.Launch || binding != launch.BindingID {
		return core.ErrReportStale
	}
	_, err = reportSubmitter(writer, project, input, launch)
	return err
}
