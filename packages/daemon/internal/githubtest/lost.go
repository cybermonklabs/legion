package githubtest

import (
	"net/http"
	"net/http/httptest"
)

func TookThenLost(w http.ResponseWriter, r *http.Request, apply func(http.ResponseWriter, *http.Request) bool) int {
	made := httptest.NewRecorder()
	status := 0
	if apply(made, r) {
		status = made.Code
	}
	w.WriteHeader(http.StatusBadGateway)
	return status
}
