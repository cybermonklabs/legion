package issues

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueCloseRefusalBody struct {
	core.IssueCloseRecord `dispatch:"private"`
	Outcome               string `json:"outcome" enum:"refused"`
	Code                  string `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Error                 string `json:"error"`
}

type issueCloseState struct {
	Issue          string                   `json:"issue"`
	Revision       int64                    `json:"revision" minimum:"0"`
	State          string                   `json:"state" enum:"open,closed"`
	Blockers       []core.IssueCloseBlocker `json:"blockers" nullable:"false"`
	Disposition    *string                  `json:"disposition" enum:"verified,ordinary,cancelled"`
	CloseRequestID *string                  `json:"close_request_id" format:"uuid"`
	CloseSequence  int64                    `json:"close_sequence,omitempty" minimum:"1"`
	FoldedInto     string                   `json:"folded_into,omitempty"`
	Reason         string                   `json:"reason,omitempty"`
	Request        *core.IssueCloseRecord   `json:"request"`
}

var (
	closeInputRefusal        = apicode.Refusal{Condition: apicode.CloseInputInvalid, Code: apicode.CloseInput}
	closeCallerRefusal       = apicode.Refusal{Condition: apicode.CloseCallerNotPermitted, Code: apicode.CloseCallerForbidden}
	closeRequestRefusal      = apicode.Refusal{Condition: apicode.CloseRequestChanged, Code: apicode.CloseRequestReused}
	closeRevisionRefusal     = apicode.Refusal{Condition: apicode.CloseRevisionMoved, Code: apicode.CloseRevisionStale}
	closeChildRefusal        = apicode.Refusal{Condition: apicode.CloseChildNotDone, Code: apicode.CloseChildOpen}
	closePullRequestRefusal  = apicode.Refusal{Condition: apicode.ClosePullRequestStillOpen, Code: apicode.ClosePullRequestOpen}
	closeDeliveryRefusal     = apicode.Refusal{Condition: apicode.CloseDeliveryAbsent, Code: apicode.CloseDeliveryMissing}
	closeCheckFailedRefusal  = apicode.Refusal{Condition: apicode.CloseCheckStandsFailed, Code: apicode.CloseCheckFailed}
	closeCheckPendingRefusal = apicode.Refusal{Condition: apicode.CloseCheckNotPassed, Code: apicode.CloseCheckPending}
	closeDefectRefusal       = apicode.Refusal{Condition: apicode.CloseDefectRecorded, Code: apicode.CloseDefectOpen}
	closeAskRefusal          = apicode.Refusal{Condition: apicode.CloseAskNotSettled, Code: apicode.CloseAskOpen}
)

func (s *Server) writeCloseRecord(w http.ResponseWriter, r *http.Request, record core.IssueCloseRecord) {
	if wrapped, ok := w.(*core.WriteRecipientWriter); ok {
		w = wrapped.Unwrap()
	}
	if record.Code == nil {
		core.WriteJSON(w, http.StatusOK, record)
		return
	}
	code, _ := apicode.ByName(*record.Code)
	core.WriteBody(w, r, code, 0, func(name string) any {
		return issueCloseRefusalBody{IssueCloseRecord: record, Outcome: record.Outcome, Code: name, Error: record.Reason}
	})
}

func readNewestCloseRecord(ctx context.Context, q core.Queryer, issue string) (*core.IssueCloseRecord, error) {
	record, err := core.ScanCloseRecord(q.QueryRow(ctx, `select `+core.CloseRecordColumns+` from issue_close_requests
		where issue_key = $1 order by answered_at desc, request_id desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest close request of %s: %w", issue, err)
	}
	return &record, nil
}

func (s *Server) ReadVerifiedCloseState(ctx context.Context, issueKey string) (*core.VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.VerifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &core.VerifiedCloseCheckRead{Close: &core.CloseCheckRead{Inputs: inputs, Verified: true}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := s.VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if _, err := core.DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.Checks = checks
	read.Close.Containing = reader.ContainingMerges
	read.Close.Branches = maps.Clone(reader.Live().Observed)
	read.ExactCommits = reader.ExactCommits
	read.Close.Deploys = core.CheckedDeployReads(checks, reader.Deploys)
	return read, nil
}

func (s *Server) verifiedCloseStateBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *core.VerifiedCloseCheckRead, sees func(string) bool) ([]core.CloseBlock, error) {
	if read == nil {
		return nil, core.ErrStaleCloseChecks
	}
	if err := s.ConfirmLiveCloseRead(ctx, q, issue.Key, read.Close); err != nil {
		return nil, err
	}
	return core.CloseBlockers(ctx, q, issue, read.Checks, sees, nil)
}
