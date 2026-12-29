//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AuthorOpenAsks(t *testing.T, handler http.Handler, sessionID string) map[string]askroutes.OpenAsk {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?author_session="+sessionID, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read the author's open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	rows := map[string]askroutes.OpenAsk{}
	for _, ask := range DecodeBody[askroutes.OpenAsksResponse](t, response).Asks {
		rows[ask.ID] = ask
	}
	return rows
}

func SpecIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	response := AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "actor": SessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return UnassignIssue(t, handler, DecodeBody[model.Issue](t, response).Key)
}
