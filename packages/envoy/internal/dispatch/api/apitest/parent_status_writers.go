//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func RequireParentStatusConflict(t *testing.T, request string, response *httptest.ResponseRecorder, holds string) {
	t.Helper()
	var refusal struct {
		Code   string `json:"code"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusConflict || refusal.Code != "PARENT_STATUS_CONFLICT" {
		t.Errorf("%s: status=%d body=%.300s, want 409 PARENT_STATUS_CONFLICT naming %s", request, response.Code, response.Body.String(), holds)
		return
	}
	named := make([]string, 0, len(refusal.Issues))
	for _, issue := range refusal.Issues {
		named = append(named, issue.Key)
	}
	slices.Sort(named)
	var want []string
	if holds != "" {
		want = []string{holds}
	}
	if named = slices.Compact(named); !slices.Equal(named, want) {
		t.Errorf("%s: the refusal names %q, want %q", request, named, want)
	}
}
