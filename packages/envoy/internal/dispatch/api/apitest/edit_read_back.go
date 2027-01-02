//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

type EditReadBack struct {
	Applied int    `json:"applied"`
	Changed bool   `json:"changed"`
	Written string `json:"written"`
}

func ApplyEdit(t *testing.T, handler http.Handler, artifactID string, body map[string]any) EditReadBack {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[EditReadBack](t, response)
}
