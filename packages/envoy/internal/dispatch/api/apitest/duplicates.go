//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func CreateIssueRequest(t *testing.T, handler http.Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
}

func CreateIssueOnTheSide(t *testing.T, handler http.Handler, body map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return StartJSONRequest(t, t.Context(), handler, http.MethodPost, "/api/v2/issues", body)
}

func CreateDuplicateTestProject(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": key + " project",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project %q: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

func RequireCreatedIssue(t *testing.T, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

type DuplicateRefusal struct {
	Error      string                     `json:"error"`
	Code       string                     `json:"code"`
	Candidates []model.DuplicateCandidate `json:"candidates"`
}

func RequireDuplicateRefusal(t *testing.T, response *httptest.ResponseRecorder) DuplicateRefusal {
	t.Helper()
	if response.Code != http.StatusConflict {
		t.Fatalf("near copy: status=%d body=%s", response.Code, response.Body.String())
	}
	body := DecodeBody[DuplicateRefusal](t, response)
	if body.Code != "POSSIBLE_DUPLICATE" {
		t.Fatalf("refusal code = %q, want POSSIBLE_DUPLICATE", body.Code)
	}
	return body
}

func NearCopyVerdictBound(t testing.TB) time.Duration {
	t.Helper()
	return SharedWaitBound(t)
}

const (
	DuplicateSpecAstrolabe = "The astrolabe's calibration drifts whenever the gnomon is reseated, " +
		"so every altitude reading taken after a reseat is wrong by a constant offset. " +
		"Record the offset at each reseat and subtract it from the altitude the dial reports."
	DuplicateSpecHarvest = "Orchard pickers cannot log a crate until the weighbridge answers, " +
		"and the weighbridge answers only while the loading dock has power. " +
		"Buffer each crate locally and reconcile the weights when the dock comes back."
)

func DuplicateCopyBody(project string) map[string]any {
	return map[string]any{
		"project": project, "title": "Astrolabe calibration drifts after a reseat", "spec": DuplicateSpecAstrolabe,
	}
}

type GateBoundStandIn struct {
	Began chan context.Context
}

func (s GateBoundStandIn) Read(ctx context.Context) error {
	s.Began <- ctx
	<-ctx.Done()
	return ctx.Err()
}
