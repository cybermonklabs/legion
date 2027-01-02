//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (tour *RouteTour) Definition(t *testing.T) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/definitions", map[string]any{
		"ask_id": tour.Ask(t, tour.Issue(t)), "words": []string{"tour"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("define the tour's words: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}
