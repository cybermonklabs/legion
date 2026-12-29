//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func InboxFor(t *testing.T, handler http.Handler, login, filter string) []core.InboxAskForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee="+filter, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's inbox (?assignee=%s): status=%d body=%s", login, filter, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]core.InboxAskForTest](t, response)
}

func BlockAskOf(t *testing.T, handler http.Handler, artifactID, blockID string) string {
	t.Helper()
	for _, row := range InboxFor(t, handler, "alice", "") {
		if row.BlockID != nil && *row.BlockID == blockID &&
			row.BlockArtifact != nil && row.BlockArtifact.ID == artifactID {
			return row.ID
		}
	}
	t.Fatalf("no ask stands for the %q block of %s", blockID, artifactID)
	return ""
}
