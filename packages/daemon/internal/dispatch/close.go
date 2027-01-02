package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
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

	Verification *CloseVerification `json:"verification"`
}

type CloseBlocker struct {
	Rule   string       `json:"rule"`
	Keys   []string     `json:"keys"`
	Count  int          `json:"count"`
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
	Repository  string                  `json:"repository"`
	PullRequest int                     `json:"pull_request"`
	MergeCommit string                  `json:"merge_commit"`
	HasResult   *bool                   `json:"has_result"`
	Checks      []CloseOutstandingCheck `json:"checks"`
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

// CheckResults is Dispatch's answer to GET /api/v2/issues/{key}/checks with results=standing: each check of the issue's
// Verification document with its newest result and the results its pass stands on.
type CheckResults struct {
	Issue  string             `json:"issue"`
	Checks []CheckWithResults `json:"items"`
}

// CheckWithResults is one check of the Verification document, whether a pass of it stands, and the results read with it.
type CheckWithResults struct {
	BlockID    string            `json:"block_id"`
	Issue      string            `json:"issue_key"`
	When       string            `json:"when"`
	Results    []CheckResult     `json:"results"`
	PassStands CheckPassStanding `json:"pass_stands"`
}

// CheckPassStanding says whether a pass of a check stands, and names the results it stands on.
type CheckPassStanding struct {
	Answer  string   `json:"answer"`
	Results []string `json:"results"`
}

// CheckResult is one recorded result of a check. CreatedAt is Dispatch's time of the record, the time its result.recorded
// event carries too.
type CheckResult struct {
	ID           string              `json:"id"`
	CheckIssue   string              `json:"check_issue_key"`
	Check        string              `json:"check_block_id"`
	Verdict      string              `json:"verdict"`
	Commit       string              `json:"commit_sha"`
	CreatedAt    time.Time           `json:"created_at"`
	CommitStands *ResultCommitStands `json:"commit_stands"`
}

// ResultCommitStands says whether a result's commit stands at a basis of its check, and at which.
type ResultCommitStands struct {
	Answer string       `json:"answer"`
	Basis  *ResultBasis `json:"basis"`
}

// ResultBasis is the merge a result's commit stands at.
type ResultBasis struct {
	MergeCommit string `json:"merge_commit"`
}

// ResultAtBasis is the answer of a result whose commit stands at its check's basis, and ResultPass the verdict of a
// passing result.
const (
	ResultAtBasis = "at_basis"
	ResultPass    = "pass"
)

// CheckResultsReader reads the checks of an issue with their standing results.
type CheckResultsReader interface {
	ReadCheckResults(context.Context, string) (CheckResults, error)
}

const checkResultsPage = 200

// ReadCheckResults reads each check of the issue's Verification document with its newest result and the results that
// decide whether its pass stands, page by page.
func (c *HTTPClient) ReadCheckResults(ctx context.Context, issue string) (CheckResults, error) {
	read := CheckResults{Issue: issue}
	for offset := 0; ; {
		var page CheckResults
		path := fmt.Sprintf("/api/v2/issues/%s/checks?results=standing&comparisons=none&limit=%d&offset=%d",
			url.PathEscape(issue), checkResultsPage, offset)
		if err := c.request(ctx, http.MethodGet, path, nil, &page); err != nil {
			return CheckResults{}, err
		}
		read.Checks = append(read.Checks, page.Checks...)
		if len(page.Checks) < checkResultsPage {
			return read, nil
		}
		offset += len(page.Checks)
	}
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
