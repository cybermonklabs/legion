package githubtest

import (
	"net/http"
	"net/http/httptest"
)

// TookThenLost makes the write r with apply, as GitHub takes it, into a recorder, and answers the
// caller 502 in place of GitHub's answer: a hop in front of GitHub that lost the answer to a write
// GitHub made. It answers the status apply wrote, or 0 where apply did not handle r.
func TookThenLost(w http.ResponseWriter, r *http.Request, apply func(http.ResponseWriter, *http.Request) bool) int {
	made := httptest.NewRecorder()
	status := 0
	if apply(made, r) {
		status = made.Code
	}
	w.WriteHeader(http.StatusBadGateway)
	return status
}
