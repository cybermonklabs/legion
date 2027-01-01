//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"testing"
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
