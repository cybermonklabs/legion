//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CorrectTitle(t *testing.T, handler http.Handler, artifactID, name string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+artifactID, map[string]any{"name": name}, "alice")
}

func CorrectedTitle(t *testing.T, handler http.Handler, artifactID, name string) model.Artifact {
	t.Helper()
	response := CorrectTitle(t, handler, artifactID, name)
	if response.Code != http.StatusOK {
		t.Fatalf("correct the title to %q: status=%d body=%s", name, response.Code, response.Body.String())
	}
	corrected := DecodeBody[model.Artifact](t, response)
	corrected.Versions = DocumentVersions(t, handler, artifactID)
	return corrected
}

func ReadDocument(t *testing.T, handler http.Handler, artifactID string) model.Artifact {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read document %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	read := DecodeBody[model.Artifact](t, response)
	read.Versions = DocumentVersions(t, handler, artifactID)
	return read
}

func TitleIssue(t *testing.T, handler http.Handler, title string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}
