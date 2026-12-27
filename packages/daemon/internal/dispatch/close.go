package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// CloseRevisionStale is Dispatch's refusal of a close request whose expected revision is not the
// issue's current one; a new request at the current revision, under a new request ID, may close it.
const CloseRevisionStale = "CLOSE_REVISION_STALE"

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
	var record CloseRecord
	err := c.request(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(issue)+"/close", request, &record)
	return record, err
}

// CloseState is Dispatch's answer to GET /api/v2/issues/{key}/close: whether the issue is closed,
// verified or ordinary once it is, and the record of its newest close request, if it has one.
type CloseState struct {
	Issue       string       `json:"issue"`
	Revision    int64        `json:"revision"`
	State       string       `json:"state"`
	Disposition string       `json:"disposition"`
	Request     *CloseRecord `json:"request"`
}

// ReadCloseState reads what blocks the issue's verified close and how it closed.
func (c *HTTPClient) ReadCloseState(ctx context.Context, issue string) (CloseState, error) {
	var state CloseState
	err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &state)
	return state, err
}

// FoldCloseSequence reads the current fold's sequence and the issue revision of the same receipt.
func (c *HTTPClient) FoldCloseSequence(ctx context.Context, issue string) (sequence, revision int64, err error) {
	var receipt struct {
		State         string `json:"state"`
		Disposition   string `json:"disposition"`
		CloseSequence int64  `json:"close_sequence"`
		Revision      int64  `json:"revision"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &receipt); err != nil {
		return 0, 0, err
	}
	if receipt.State != "closed" || receipt.Disposition != "cancelled" {
		return 0, receipt.Revision, nil
	}
	if receipt.CloseSequence <= 0 || receipt.CloseSequence > receipt.Revision {
		return 0, 0, fmt.Errorf("Dispatch close of %s has sequence %d at revision %d", issue, receipt.CloseSequence, receipt.Revision)
	}
	return receipt.CloseSequence, receipt.Revision, nil
}
