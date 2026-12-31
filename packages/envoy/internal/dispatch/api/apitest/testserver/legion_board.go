//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func LegionBoardOf(t *testing.T, handler http.Handler, project string) core.LegionBoardResponseForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/legion/board", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET the board of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.LegionBoardResponseForTest](t, response)
}

func LegionCard(t *testing.T, board core.LegionBoardResponseForTest, key string) core.LegionBoardCardForTest {
	t.Helper()
	card, held := LegionCardHeld(board, key)
	if !held {
		t.Fatalf("the board holds no card for %s", key)
	}
	return card
}
