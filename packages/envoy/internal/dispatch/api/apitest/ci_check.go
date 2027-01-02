//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	CiCheckRun             = "go-test"
	CiCheckNegativeControl = "Break the build and watch the run fail."
)

const (
	CiCheckKept     = `negative_control="` + CiCheckNegativeControl + `" ci_check="` + CiCheckRun + `"`
	CiCheckOrdinary = `negative_control="` + CiCheckNegativeControl + `"`
)

func CiCheckBlock(id, attributes string) string {
	return ":::check{#" + id + " " + attributes + "}\nThe server builds at the head.\n:::\n"
}

func UploadVerification(t *testing.T, handler http.Handler, issueKey, content string) *httptest.ResponseRecorder {
	t.Helper()
	artifacts := "/api/v1/issues/" + issueKey + "/artifacts"
	return DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "verification.md", "content": content,
		"precondition": UploadBaseNamed(t, handler, artifacts, "verification.md"),
	}, "alice")
}

func ApplyOp(t *testing.T, handler http.Handler, artifactID string, op map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return EditDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{op}})
}

// ApplyOpFrom is ApplyOp with the precondition that the caller read.
func ApplyOpFrom(t *testing.T, handler http.Handler, artifactID string, precondition map[string]string, op map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return EditDocument(t, handler, artifactID, map[string]any{"ops": []map[string]any{op}, "precondition": precondition})
}
