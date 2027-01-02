//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func CheckImportReceipt(t *testing.T, response *httptest.ResponseRecorder, id, plan string, events int) {
	t.Helper()
	receipt := DecodeBody[struct {
		ID         string `json:"import_id"`
		Plan       string `json:"plan_id"`
		Recipients struct {
			Events []int64 `json:"event_ids"`
		} `json:"write_recipients"`
	}](t, WantStatus(t, "read the import receipt", response, http.StatusOK))
	if receipt.ID != id || receipt.Plan != plan || len(receipt.Recipients.Events) != events {
		t.Fatalf("receipt = %+v, want import %s, plan %s and %d newly appended events", receipt, id, plan, events)
	}
}

// LaunchedRuns answers how many of the attempts of an import an agent took up: the import appends
// one step.recorded for each of them.
func LaunchedRuns(attempts []map[string]any) int {
	launched := 0
	for _, attempt := range attempts {
		if attempt["launches"] != nil {
			launched++
		}
	}
	return launched
}
