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
	Issue       string         `json:"issue"`
	Revision    int64          `json:"revision"`
	State       string         `json:"state"`
	Disposition string         `json:"disposition"`
	Request     *CloseRecord   `json:"request"`
	Blockers    []CloseBlocker `json:"blockers"`

	HeldChildReady bool               `json:"held_child_ready"`
	Verification   *CloseVerification `json:"verification"`
}

type CloseBlocker struct {
	Rule   string       `json:"rule"`
	Checks []CloseCheck `json:"checks"`
}

type CloseCheck struct {
	Check       string `json:"check"`
	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request"`
	MergeCommit string `json:"merge_commit"`
	ResultID    string `json:"result_id"`
}

type CloseVerification struct {
	Deliveries []CloseVerificationDelivery `json:"deliveries"`
}

type CloseVerificationDelivery struct {
	Repository            string                  `json:"repository"`
	PullRequest           int                     `json:"pull_request"`
	MergeCommit           string                  `json:"merge_commit"`
	HasResult             *bool                   `json:"has_result"`
	AssignedChecksPending bool                    `json:"assigned_checks_pending"`
	Checks                []CloseOutstandingCheck `json:"checks"`
}

type CloseOutstandingCheck struct {
	Check    string `json:"check"`
	ResultID string `json:"result_id"`
}

// ReadCloseState reads what blocks the issue's verified close and how it closed.
func (c *HTTPClient) ReadCloseState(ctx context.Context, issue string) (CloseState, error) {
	var state CloseState
	err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close", nil, &state)
	return state, err
}

// ReadVerificationCloseState reads deliveries and their outstanding checks, optionally filtered by a recorded result.
func (c *HTTPClient) ReadVerificationCloseState(ctx context.Context, issue, result string) (CloseState, error) {
	if result == "" {
		result = "all"
	}
	var state CloseState
	err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(issue)+"/close?verification="+url.QueryEscape(result), nil, &state)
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
