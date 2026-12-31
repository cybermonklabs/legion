//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ResolvedWant struct {
	Key           string
	Own, Resolved *int
	From          string
}

func ReadResolved(t *testing.T, handler http.Handler, key string) model.Issue {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return DecodeBody[model.Issue](t, response)
}

func ListResolved(t *testing.T, handler http.Handler, query string) []displaymodel.IssueSummary {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return DecodeBody[[]displaymodel.IssueSummary](t, response)
}

const (
	ArchitectOfA    = "ses-architect-of-a"
	ArchitectOfM0   = "ses-architect-of-m0"
	ImplementerOfM0 = "ses-implementer-of-m0"
	ArchitectOfB    = "ses-architect-of-b"
	ClaimantOfM0    = "ses-claimant-of-m0"
)
