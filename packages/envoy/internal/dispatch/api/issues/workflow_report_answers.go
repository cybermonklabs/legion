package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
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
	ctx := write.request.Context()
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	var refusal *apicode.Refused
	if !keyed || !errors.As(decision, &refusal) {
		return nil, decision
	}
	code, status, _, _ := apirefusal.RenderCode(core.RequestRefusalForm(write.request), refusal.Code, 0)
	if status != http.StatusConflict && refusal.Code != apicode.RunReportInput && refusal.Code != apicode.RunReportMissing &&
		refusal.Code != apicode.DecisionBlockInBody && refusal.Code != apicode.CapExceeded {
		return nil, decision
	}
	held, err := store.ExecLockWaitTag(ctx, write.tx, `
		select request_digest from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		for update
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("lock the refused report's request key: %w", err)
	}
	if held.RowsAffected() != 1 {
		return nil, core.ErrRequestKeyTakenOver
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null
	`, claim.Login, claim.Key, claim.Attempt, write.Issue, write.Run, launch, write.writer.Caller.ID, status, code, refusal.Message, claim.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("keep the refused report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return nil, core.ErrRequestKeyTakenOver
	}
	return runReportRefusal{code: refusal.Code, message: refusal.Message}, nil
}

func (write *runReportWrite) keepAcceptance(receipt report.Receipt) error {
	ctx := write.request.Context()
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return core.ErrRequestKeyTakenOver
	}
	answer, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode the accepted report answer: %w", err)
	}
	tag, err := write.tx.Exec(ctx, `
		insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
		select login, idempotency_key, request_digest, $4, $5, $6
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null
	`, claim.Login, claim.Key, claim.Attempt, write.writer.Caller.ID, receipt.ID, answer, claim.CreatedAt)
	if err != nil {
		return fmt.Errorf("keep the accepted report answer: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return core.ErrRequestKeyTakenOver
	}
	return nil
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
	var originalReply []byte
	var refusalBody apirefusal.ErrorBody
	err = pool.QueryRow(r.Context(), `
		select issue_key, run_id::text, launch, submitter_session, request_digest, code, reason, '', null::bytea
		from workflow_run_report_refusals where key_owner = $1 and request_key = $2
		union all
		select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
		       accepted.request_digest, '', '', receipt.id::text, accepted.original_reply
		from workflow_run_report_acceptances accepted
		join workflow_run_reports receipt on receipt.id = accepted.receipt_id
		where accepted.key_owner = $1 and accepted.request_key = $2
	`, owner, key).Scan(&target.Issue, &target.Run, &launch, &submitter, &keptDigest,
		&refusalBody.Code, &refusalBody.Error, &receipt, &originalReply)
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
	if writer.Caller.ID != submitter {
		s.WriteHandlerError(w, r, core.ErrReportSession)
		return true
	}
	if sent, _, err := core.RequestKeyHeader(r); err == nil {
		sent.Echo(w)
	}
	ctx, viewer, err := core.SnapshotViewerOf(core.WithRequestViewer(r.Context(), writer.Caller), pool)
	if err == nil {
		ctx, err = apiaccess.HideUnseenIssue(ctx, pool, r, viewer)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	r = r.WithContext(ctx)
	if err := s.checkRunReportKeyCaller(r, writer); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if requested != target || core.V2Body[report.Submission](r).Launch != launch || digest != keptDigest {
		s.WriteHandlerError(w, r, core.Errorf(apicode.KeyReused, "this report key holds a different request: send the changed request under a new key"))
		return true
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if receipt != "" {
		s.replayRunReport(w, r, core.RunReportRecovery{Receipt: receipt}, originalReply)
		return true
	}
	core.LeaveOwnStepOut(ctx)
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
	s.readRunReport(w, r, r.PathValue("receipt"), legionkit.ErrReportMissing, core.RunReportRecovery{})
}

func (s *Server) replayRunReport(w http.ResponseWriter, r *http.Request, point core.RunReportRecovery, stored []byte) {
	if point.Answer == nil && len(stored) != 0 {
		var answer report.Receipt
		if err := json.Unmarshal(stored, &answer); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("read the original report answer: %w", err))
			return
		}
		point.Answer = &answer
	}
	s.readRunReport(w, r, point.Receipt, legionkit.ErrReportMissing, point)
}

func (s *Server) readRunReport(w http.ResponseWriter, r *http.Request, named string, missing error, point core.RunReportRecovery) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	target, err := core.RunReportTargetNaming(r, named)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	if access.HidesIssue(ctx, target.Issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	project, err := readRunReportAccess(ctx, pool, writer, target)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	replay := point.Receipt != ""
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
		if replay {
			input := core.V2Body[report.Submission](r)
			_, err = reportSubmitter(r, writer, project, input, receipt.Session)
			if err == nil {
				err = checkReportReplayBinding(ctx, pool, input, receipt)
			}
		} else if !writer.ProvesProjectDaemon(project) && writer.Caller.ID != receipt.Session {
			err = core.ErrReportSession
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if replay {
		if point.Answer == nil {
			s.WriteHandlerError(w, r, errors.New("the request key has no original report answer"))
			return
		}
		routing.WriteJSON(w, http.StatusOK, *point.Answer)
		return
	}
	read := core.RunReportRead{Receipt: receipt}
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	documentkit.ShapeHandoffBody(reader, read.Body, &read.FieldTrees)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, read)
}

func checkReportReplayBinding(ctx context.Context, pool *store.Pool, input report.Submission, receipt report.Receipt) error {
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
	return nil
}
