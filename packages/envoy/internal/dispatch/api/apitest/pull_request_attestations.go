//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func NamedAttestationPath(prefix, issue, pair string) string {
	if pair == "" {
		return prefix + "/issues/" + issue + "/attestations/1/a/c/1"
	}
	return prefix + "/issues/" + issue + "/pull-request-attestations/1/a/c/1/" + pair
}

func ListedAttestations(t *testing.T, handler http.Handler, prefix, issue string) []model.AttestationRecord {
	t.Helper()
	got := DispatchRequest(t, handler, http.MethodGet, prefix+"/issues/"+issue+"/attestations", nil, "alice")
	if got.Code != http.StatusOK {
		t.Fatalf("GET attestations: %d %s", got.Code, got.Body.String())
	}
	return DecodeBody[model.IssueAttestations](t, got).Attestations
}

func NamedAttestation(t *testing.T, handler http.Handler, prefix, issue, pair string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return SessionRequest(t, handler, http.MethodPut, NamedAttestationPath(prefix, issue, pair), body)
}

func RequireAttestationResponse(t *testing.T, got *httptest.ResponseRecorder) model.AttestationRecord {
	t.Helper()
	if got.Code != http.StatusOK {
		t.Fatalf("PUT attestation returned %d, want 200: %s", got.Code, got.Body.String())
	}
	return DecodeBody[model.AttestationRecord](t, got)
}
