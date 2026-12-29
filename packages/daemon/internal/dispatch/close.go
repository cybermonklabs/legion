package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// CloseRevisionStale is Dispatch's refusal of a close request whose expected revision is not the
// issue's current one; a new request at the current revision, under a new request ID, may close it.
const CloseRevisionStale = "CLOSE_REVISION_STALE"

const (
	CloseCheckFailed      = "CLOSE_CHECK_FAILED"
	CloseCheckPending     = "CLOSE_CHECK_PENDING"
	CloseChecksNotPassing = "ISSUE_CHECKS_NOT_PASSING"
	CloseChecksUnreadable = "ISSUE_CHECKS_UNREADABLE"
)

type CloseRequest struct {
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

// CloseRecord is Dispatch's record of one close request, the answer of the request and of each
// repeat of its ID. A refusal arrives as an *Error whose code and message are the record's.
type CloseRecord struct {
	Issue            string `json:"issue"`
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Outcome          string `json:"outcome"`
	Code             string `json:"code,omitempty"`
	Reason           string `json:"reason"`
	Revision         int64  `json:"revision"`
}

// RequestClose asks Dispatch's verified close for the issue. Dispatch decides from its own basis.
func (c *HTTPClient) RequestClose(ctx context.Context, issue string, request CloseRequest) (CloseRecord, error) {
	var reply struct {
		CloseRecord
		ExpectedRevision *int64 `json:"expected_revision"`
		Revision         *int64 `json:"revision"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/close", request, &reply); err != nil {
		return CloseRecord{}, err
	}
	record := reply.CloseRecord
	if record.Issue != issue || record.RequestID != request.RequestID || record.Code != "" ||
		reply.ExpectedRevision == nil || *reply.ExpectedRevision != request.ExpectedRevision ||
		reply.Revision == nil || *reply.Revision < 0 ||
		record.Outcome != "closed" && record.Outcome != "already_closed" ||
		record.Outcome == "closed" && *reply.Revision <= request.ExpectedRevision {
		return CloseRecord{}, fmt.Errorf("Dispatch returned no matching close receipt for %s at revision %d", issue, request.ExpectedRevision)
	}
	record.ExpectedRevision, record.Revision = *reply.ExpectedRevision, *reply.Revision
	return record, nil
}

type CloseBlocker struct {
	Rule string `json:"rule"`
}

// CloseState is Dispatch's answer to GET /api/v2/issues/{key}/close, including what blocks
// verified close and the newest and winning close requests, when present.
type CloseState struct {
	Issue          string         `json:"issue"`
	Revision       int64          `json:"revision"`
	State          string         `json:"state"`
	Blockers       []CloseBlocker `json:"blockers"`
	Recheck        bool           `json:"recheck"`
	Disposition    string         `json:"disposition"`
	Request        *CloseRecord   `json:"request"`
	CloseRequestID string         `json:"close_request_id"`
	WinningRequest *CloseRecord   `json:"winning_request"`
}

// ReadCloseState reads what blocks the issue's verified close and how it closed.
func (c *HTTPClient) ReadCloseState(ctx context.Context, issue string) (CloseState, error) {
	var state CloseState
	err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &state)
	return state, err
}

// FoldCloseSequence reads the current fold's sequence and the issue revision of the same receipt.
// A fold is a cancelled close that names no close request: its close_request_id is null. A parent's
// reasoned cancellation is cancelled too, but names its close request, so it is no fold; nor is a
// receipt that leaves close_request_id out, which cannot tell the two apart.
func (c *HTTPClient) FoldCloseSequence(ctx context.Context, issue string) (sequence, revision int64, err error) {
	var receipt struct {
		State          string          `json:"state"`
		Disposition    string          `json:"disposition"`
		CloseSequence  int64           `json:"close_sequence"`
		CloseRequestID json.RawMessage `json:"close_request_id"`
		Revision       int64           `json:"revision"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &receipt); err != nil {
		return 0, 0, err
	}
	if receipt.State != "closed" || receipt.Disposition != "cancelled" || string(receipt.CloseRequestID) != "null" {
		return 0, receipt.Revision, nil
	}
	if receipt.CloseSequence <= 0 || receipt.CloseSequence > receipt.Revision {
		return 0, 0, fmt.Errorf("Dispatch close of %s has sequence %d at revision %d", issue, receipt.CloseSequence, receipt.Revision)
	}
	return receipt.CloseSequence, receipt.Revision, nil
}
