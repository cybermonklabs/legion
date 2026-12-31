//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NearCopyVerdictOptions(t *testing.T) TestServerOptions {
	t.Helper()
	return TestServerOptions{
		Clock: clocktest.Held(), Settle: apitest.PastTheRun, DuplicateBound: apitest.NearCopyVerdictBound(t),
	}
}

func NewDuplicateTestHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, NearCopyVerdictOptions(t))
	return handler, database
}

func CreatedSuggestions(t *testing.T, response *httptest.ResponseRecorder) displaymodel.Suggestions {
	t.Helper()
	return apitest.DecodeBody[struct {
		Advice struct {
			Suggestions displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}](t, response).Advice.Suggestions
}

func RequireAnsweredCreate(t *testing.T, response *httptest.ResponseRecorder) model.Issue {
	t.Helper()
	issue := apitest.RequireCreatedIssue(t, response)
	if check := CreatedSuggestions(t, response).NearCopyCheck; check != "" {
		t.Fatalf("create %s went in unchecked: near_copy_check=%q", issue.Key, check)
	}
	return issue
}
