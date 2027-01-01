//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ForeignChildOpenAnswer struct {
	Code   string `json:"code"`
	Error  string `json:"error"`
	Issues []struct {
		Key     string `json:"key"`
		Project string `json:"project"`
		Status  string `json:"status"`
	} `json:"issues"`
}

func CreateIssueUnder(t *testing.T, handler http.Handler, project, title, parent string, fields map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	for name, value := range fields {
		body[name] = value
	}
	return DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
}

func CreatedIssue(t *testing.T, what string, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}
