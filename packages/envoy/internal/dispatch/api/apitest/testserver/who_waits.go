//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"

	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

func InboxFor(t *testing.T, handler http.Handler, login, filter string) []inbox.InboxAskForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee="+filter, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's inbox (?assignee=%s): status=%d body=%s", login, filter, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[[]inbox.InboxAskForTest](t, response)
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

func AuthorOpenAsks(t *testing.T, handler http.Handler, sessionID string) map[string]askroutes.OpenAsk {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?author_session="+sessionID, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read the author's open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	rows := map[string]askroutes.OpenAsk{}
	for _, ask := range apitest.DecodeBody[askroutes.OpenAsksResponse](t, response).Asks {
		rows[ask.ID] = ask
	}
	return rows
}
