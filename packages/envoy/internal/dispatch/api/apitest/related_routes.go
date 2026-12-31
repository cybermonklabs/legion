//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func GetRelated(t *testing.T, handler http.Handler, project string, params url.Values) TestSuggestions {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/related?"+params.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET related %v: status=%d body=%s", params, response.Code, response.Body.String())
	}
	return DecodeBody[TestSuggestions](t, response)
}

func RelatedOwners(suggestions TestSuggestions) []string {
	owners := make([]string, len(suggestions.Related))
	for index, item := range suggestions.Related {
		owners[index] = item.Owner.Key
	}
	return owners
}

func GetRelatedChecks(t *testing.T, handler http.Handler, params url.Values) (model.RelatedChecksReport, string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/related-checks?"+params.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET related-checks %v: status=%d body=%s", params, response.Code, response.Body.String())
	}
	return DecodeBody[model.RelatedChecksReport](t, response), response.Body.String()
}
