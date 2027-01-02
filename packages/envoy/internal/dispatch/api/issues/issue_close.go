package issues

import (
	"context"
	"errors"
	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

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
		routing.WriteJSON(w, http.StatusOK, record)
		return
	}
	code, _ := apicode.ByName(*record.Code)
	core.WriteBody(w, r, code, 0, func(name string) any {
		return issueCloseRefusalBody{IssueCloseRecord: record, Outcome: record.Outcome, Code: name, Error: record.Reason}
	})
}

func closeReasonComment(ctx context.Context, q core.Queryer, issue string, closed int64) (*string, error) {
	var comment string
	err := q.QueryRow(ctx, `
		select said.payload->>'id'
		from events closing
		join events said on said.issue_key = closing.issue_key and said.created_at = closing.created_at and said.seq > closing.seq
		join comments on comments.id = (said.payload->>'id')::uuid and comments.deleted_at is null
		where closing.issue_key = $1 and closing.seq = $2 and said.type in ('comment.created', 'message.created')
		  and said.actor->>'kind' = closing.actor->>'kind' and said.actor->>'id' = closing.actor->>'id'
		order by said.seq limit 1
	`, issue, closed).Scan(&comment)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the comment that says why %s closed: %w", issue, err)
	}
	return &comment, nil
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
