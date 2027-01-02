package issues

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// IsReportAnswerKey says that the claim of a request key failed because Dispatch keeps an answer to a
// report with that key. The trigger raises the first two names, which an older build looks for. The third
// stands for both kinds, so that a later migration can raise it while this build still runs.
func IsReportAnswerKey(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && slices.Contains([]string{
		"workflow_run_report_refusal_key", "workflow_run_report_acceptance_key", "workflow_run_report_answer_key",
	}, refused.ConstraintName)
}

func (write *runReportWrite) holdReportKey(claim core.RequestKeyClaim) (workflowstore.ReportKey, error) {
	digest, err := core.HoldRequestKey(write.request.Context(), write.tx, claim)
	return workflowstore.ReportKey{Owner: claim.Login, Key: claim.Key, Digest: digest}, err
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
	submission, err := reportSubmissionDigest(write.request)
	if err != nil {
		return nil, err
	}
	key, err := write.holdReportKey(claim)
	if err != nil {
		return nil, err
	}
	if err := workflowstore.KeepReportRefusal(ctx, write.tx, key, submission,
		workflowstore.ReportedStart{Issue: write.Issue, Run: write.Run, Launch: launch, Session: write.writer.Caller.ID},
		workflowstore.ReportRefusal{Status: status, Code: code, Reason: refusal.Message}); err != nil {
		return nil, err
	}
	if write.directTask {
		if err := write.keepReportNotice(claim, launch, submission, false, code, refusal.Message, &write.at); err != nil {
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
	ctx := write.request.Context()
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return core.ErrRequestKeyTakenOver
	}
	answer, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode the accepted report answer: %w", err)
	}
	submission, err := reportSubmissionDigest(write.request)
	if err != nil {
		return err
	}
	key, err := write.holdReportKey(claim)
	if err != nil {
		return err
	}
	if err := workflowstore.KeepReportReceipt(ctx, write.tx, key, submission, write.writer.Caller.ID, receipt.ID, answer); err != nil {
		return err
	}
	afterReceipt, err := reportPredecessor(core.V2Body[report.Submission](write.request))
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
	held, err := workflowstore.KeepsReportAnswer(r.Context(), pool, owner, key)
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
	kept, err := workflowstore.ReadReportAnswer(r.Context(), pool, owner, key)
	if errors.Is(err, pgx.ErrNoRows) {
		undecided, err := workflowstore.ReadUndecidedReport(r.Context(), pool, owner, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
		return s.refuseAnotherReport(w, r, undecided.ReportedStart, undecided.Submission, false)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if s.refuseAnotherReport(w, r, kept.ReportedStart, kept.Submission, digest == kept.Digest) {
		return true
	}
	if sent, _, err := core.RequestKeyHeader(r); err == nil {
		sent.Echo(w)
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	if kept.Refusal == nil {
		s.replayRunReport(w, r, core.RunReportRecovery{Receipt: kept.Receipt}, kept.Reply)
		return true
	}
	code, _ := apicode.ByName(kept.Refusal.Code)
	core.WriteError(w, r, code, kept.Refusal.Reason)
	return true
}

func (s *Server) refuseAnotherReport(w http.ResponseWriter, r *http.Request, held workflowstore.ReportedStart, submission []byte, sameRequest bool) bool {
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
	if writer.Caller.ID != held.Session {
		s.WriteHandlerError(w, r, core.ErrReportSession)
		return true
	}
	if !sameRequest && len(submission) != 0 {
		sent, err := reportSubmissionDigest(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
		sameRequest = subtle.ConstantTimeCompare(sent, submission) == 1
	}
	if requested == (core.RunReportTarget{Issue: held.Issue, Run: held.Run}) && core.V2Body[report.Submission](r).Launch == uint64(held.Launch) && sameRequest {
		return false
	}
	if sent, _, err := core.RequestKeyHeader(r); err == nil {
		sent.Echo(w)
	}
	s.WriteHandlerError(w, r, core.Errorf(apicode.KeyReused, "this report key holds a different request: send the changed request under a new key"))
	return true
}

func originalRunReportAnswer(ctx context.Context, tx pgx.Tx, receipt report.Receipt) (report.Receipt, error) {
	stored, err := workflowstore.OriginalReportReply(ctx, tx, receipt.ID)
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
			err = checkReportReplayBinding(r, pool, writer, project, receipt)
		} else if !writer.ProvesProjectDaemon(project) {
			err = authorizeReportReader(ctx, pool, writer, project, receipt)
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

func checkReportReplayBinding(r *http.Request, pool *store.Pool, writer core.IssueWriter, project string, receipt report.Receipt) error {
	ctx := r.Context()
	input := core.V2Body[report.Submission](r)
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
	_, err = reportSubmitter(r, writer, project, input, launch)
	return err
}
