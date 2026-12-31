package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// CloseRevisionStale is Dispatch's refusal of a close request whose expected revision is not the
// issue's current one; a new request at the current revision, under a new request ID, may close it.
const CloseRevisionStale = "CLOSE_REVISION_STALE"

type (
	CloseRequest = issues.CloseInput
	CloseRecord  = issues.CloseRecord
	CloseState   = issues.CloseState
)

// RequestClose asks Dispatch's verified close for the issue. Dispatch decides from its own basis. A
// refusal arrives as an *Error whose code and message are the record's.
func (c *HTTPClient) RequestClose(ctx context.Context, issue string, request CloseRequest) (CloseRecord, error) {
	var record CloseRecord
	err := c.request(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/close", request, &record)
	return record, err
}

// ReadCloseState reads what blocks the issue's verified close and how it closed.
func (c *HTTPClient) ReadCloseState(ctx context.Context, issue string) (CloseState, error) {
	var state CloseState
	err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &state)
	return state, err
}

const leftOutOfTheReceipt = ""

// FoldCloseSequence reads the current fold's sequence and the issue revision of the same receipt.
// A fold is a cancelled close that names no close request: its close_request_id is null. A parent's
// reasoned cancellation is cancelled too, but names its close request, so it is no fold; nor is a
// receipt that leaves close_request_id out, which cannot tell the two apart.
func (c *HTTPClient) FoldCloseSequence(ctx context.Context, issue string) (sequence, revision int64, err error) {
	receipt := CloseState{CloseRequestID: new(leftOutOfTheReceipt)}
	if err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &receipt); err != nil {
		return 0, 0, err
	}
	if receipt.State != "closed" || deref(receipt.Disposition) != "cancelled" || receipt.CloseRequestID != nil {
		return 0, receipt.Revision, nil
	}
	if receipt.CloseSequence <= 0 || receipt.CloseSequence > receipt.Revision {
		return 0, 0, fmt.Errorf("Dispatch close of %s has sequence %d at revision %d", issue, receipt.CloseSequence, receipt.Revision)
	}
	return receipt.CloseSequence, receipt.Revision, nil
}
