//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func LegionBoardOf(t *testing.T, handler http.Handler, project string) api.LegionBoardResponseForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/board", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET the board of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.LegionBoardResponseForTest](t, response)
}

func LegionCard(t *testing.T, board api.LegionBoardResponseForTest, key string) api.LegionBoardCardForTest {
	t.Helper()
	card, held := LegionCardHeld(board, key)
	if !held {
		t.Fatalf("the board holds no card for %s", key)
	}
	return card
}
