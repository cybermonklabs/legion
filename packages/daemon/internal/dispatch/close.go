package dispatch

import (
	"context"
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
