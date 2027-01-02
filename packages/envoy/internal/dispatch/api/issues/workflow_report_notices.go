package issues

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// submittedReport is a report with what its digest and its caller's check read of the request that sent it.
type submittedReport struct {
	report.Submission
	key, run, query string
	headers         http.Header
	raw             []byte
	members         map[string]json.RawMessage
}

// decodedSubmission is the report that the decoder read from r, and nil where r sent none.
func decodedSubmission(r *http.Request) *submittedReport {
	decoded, ok := core.DecodedV2(r)
	if !ok {
		return nil
	}
	input, ok := decoded.Body.(report.Submission)
	if !ok {
		return nil
	}
	return &submittedReport{Submission: input, key: r.PathValue("key"), run: r.PathValue("run"), query: r.URL.Query().Encode(),
		headers: r.Header, raw: decoded.Raw, members: decoded.Members}
}

// digest names the method of the public address also where the report came to another one, because one key counts at
// each address of the report.
func (submitted *submittedReport) digest() ([]byte, error) {
	contentType := strings.TrimSpace(submitted.headers.Get("Content-Type"))
	if mediaType, parameters, err := mime.ParseMediaType(contentType); err == nil {
		delete(parameters, "boundary")
		contentType = mime.FormatMediaType(mediaType, parameters)
	}
	fields, err := json.Marshal([]any{
		http.MethodPut, submitted.key, submitted.run, submitted.query, contentType, submitted.headers.Values(contracts.GoingRunHeader),
	})
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	digest.Write(fields)
	if _, found := submitted.members["saved_at"]; !found {
		digest.Write(submitted.raw)
		return digest.Sum(nil), nil
	}
	parts, err := reportBodyWithoutSavedAt(submitted.raw)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		digest.Write(part)
	}
	return digest.Sum(nil), nil
}

func reportBodyWithoutSavedAt(raw []byte) ([][]byte, error) {
	skipSpace := func(at int) int {
		return len(raw) - len(bytes.TrimLeft(raw[at:], " \t\r\n"))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	before := int(decoder.InputOffset())
	for first := true; decoder.More(); first = false {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		after := int(decoder.InputOffset())
		if name != "saved_at" {
			before = after
			continue
		}
		if !first {
			comma := skipSpace(before)
			return [][]byte{raw[:comma], raw[after:]}, nil
		}
		comma := skipSpace(after)
		if comma < len(raw) && raw[comma] == ',' {
			return [][]byte{raw[:before], raw[after:comma], raw[comma+1:]}, nil
		}
		return [][]byte{raw[:before], raw[after:]}, nil
	}
	return [][]byte{raw}, nil
}

func (write *runReportWrite) keepReportNotice(claim core.RequestKeyClaim, launch int64, digest []byte, pending bool, code, reason string, due *time.Time) error {
	// The digest preserves malformed input for replay. A notice can link only a valid receipt.
	afterReceipt, _ := reportPredecessor(write.submitted.Submission)
	_, err := write.tx.Exec(write.ctx, `insert into workflow_run_report_notices
		(key_owner, request_key, pending, issue_key, recipient_issue_key, run_id, launch, submitter_session, submission_digest, after_receipt, code, reason, due_at)
		values ($1, $2, $3, $4, $5, $6::uuid, $7, $8, $9, nullif($10, '')::uuid, $11, $12, $13)
		on conflict (key_owner, request_key, pending) do nothing`, claim.Login, claim.Key, pending, write.Issue,
		cmp.Or(write.teamIssue, write.Issue), write.Run, launch, write.writer.Caller.ID, digest, afterReceipt, code, reason, due)
	return err
}

func (s *Server) rememberPendingRunReport(write runReportWrite, refusal *apicode.Refused) {
	input := write.submitted
	claim, keyed := write.ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if input == nil || !keyed {
		return
	}
	write.ctx = store.AsideFromRequest(write.ctx)
	_, _, err := s.commitRunReport(write, false, func(w *runReportWrite) (any, error) {
		ctx, project := w.ctx, w.executingProject()
		if w.writer.ProvesProjectDaemon(project) {
			return nil, nil
		}
		launch, err := readReportSubmissionLaunch(ctx, w.tx, w.writer, project, w.RunReportTarget, int64(input.Launch))
		if err != nil || launch.Placement == nil {
			return nil, err
		}
		if _, err := reportSubmitter(w.writer, project, input, launch); err != nil {
			return nil, err
		}
		binding, err := core.RunReportUUID("binding_id", input.BindingID)
		if err != nil {
			return nil, err
		}
		if binding != launch.BindingID || !launch.DurableReports {
			return nil, core.ErrReportSession
		}
		afterReceipt, err := reportPredecessor(input.Submission)
		if err != nil {
			return nil, err
		}
		current, err := w.pendingReportLaunchCurrent(launch.Number, afterReceipt)
		if err != nil || !current {
			return nil, err
		}
		var held pgconn.CommandTag
		if err := store.AsOwner(ctx, w.tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
			held, err = store.ExecLockWaitTag(ctx, tx, `select 1 from request_keys
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
				and not exists (select from workflow_run_report_refusals where key_owner = $1 and request_key = $2)
				for update`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
			return err
		}); err != nil || held.RowsAffected() == 0 {
			return nil, err
		}
		digest, err := input.digest()
		if err != nil {
			return nil, err
		}
		return nil, w.keepReportNotice(claim, launch.Number, digest, true, refusal.Code.Name(), refusal.Message, nil)
	})
	if err != nil {
		s.Log().Warn("dispatch: retain a pending report's request identity", "issue", write.Issue, "attempt", write.Run, "error", err)
	}
}

func (write *runReportWrite) pendingReportLaunchCurrent(number int64, afterReceipt string) (bool, error) {
	ctx, tx := write.ctx, write.tx
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.Issue)
	if err != nil {
		return false, err
	}
	attempt := workflow.Attempt(write.Run)
	if attempt == nil || attempt.TeamIssue != write.teamIssue || !workflow.LaunchAllowed(attempt) {
		return false, nil
	}
	latest := attempt.LatestLaunch()
	if latest == nil || latest.Number != number || latest.Retired || latest.EndedAt != nil || latest.ScopeEndedAt != nil {
		return false, nil
	}
	if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, write.RunReportTarget, number, cmp.Or(write.teamIssue, write.Issue)); err != nil {
		if errors.Is(err, core.ErrReportStale) {
			return false, nil
		}
		return false, err
	}
	_, err = workflowstore.ReportBySubmission(ctx, tx, write.Issue, write.Run, number, afterReceipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return false, err
}
