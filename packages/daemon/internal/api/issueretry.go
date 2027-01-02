package api

import (
	"net/http"
)

const (
	issueRetryPath            = "/legion/v1/issues/retry"
	AnswerIssueRetry AnswerID = "issue-retry"
)

// IssueRetryRequest was the body of POST /legion/v1/issues/retry, which is removed.
type IssueRetryRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue,omitempty"`
	All     bool   `json:"all,omitempty"`
}

// IssueRetryResponse was the answer of POST /legion/v1/issues/retry.
type IssueRetryResponse struct {
	Issues []string `json:"issues"`
}

func (s *server) removedIssueRetryRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED",
		"This route (POST /legion/v1/issues/retry) is removed: the daemon no longer stops the starts of an issue for its failures. "+
			"To start an agent again, use retry with its claim.")
}
