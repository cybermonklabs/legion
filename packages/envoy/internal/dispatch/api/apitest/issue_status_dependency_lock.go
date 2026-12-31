//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func RequireAdmitted(t *testing.T, what string, response *httptest.ResponseRecorder, sequence int64) {
	t.Helper()
	answer := DecodeBody[struct {
		AdmissionChecked bool   `json:"admission_checked"`
		Status           string `json:"status"`
		LastSeq          int64  `json:"last_seq"`
	}](t, WantStatus(t, what, response, http.StatusOK))
	if !answer.AdmissionChecked || answer.Status != "in_progress" || answer.LastSeq <= sequence {
		t.Fatalf("%s wrote %+v, want a checked in_progress beyond revision %d", what, answer, sequence)
	}
}
