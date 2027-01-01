//go:build testhooks

package apitest

import (
	"net/http"
	"net/url"
	"testing"
)

func RelatedSearch(t *testing.T, handler http.Handler, project string, check map[string]any) TestSuggestions {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects/"+project+"/related-searches", check, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("POST related-searches %v: status=%d body=%s", check, response.Code, response.Body.String())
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
