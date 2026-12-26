package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestGoingRunGrantKeepsItsPersonalTokensProjectScope(t *testing.T) {
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedGoingProject(t, handler, "SCOPE")
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "scoped going writer", "scopes": []string{model.ScopePerson}, "projects": []string{"SCOPE"},
	}, "alice")
	requireTaken(t, "mint the project-scoped personal token", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted).Token
	created := agentRequest(t, handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Read my project"}, token)
	requireTaken(t, "start a project-scoped run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	caller, err := served.goingGrantCaller(store.WithSystemWork(t.Context()), id, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if caller.actor.Credential == nil || !slices.Equal(caller.actor.Credential.Projects, []string{"SCOPE"}) {
		t.Fatalf("resumed credential = %+v; want the token's one project", caller.actor.Credential)
	}
	viewer, err := served.viewerOf(t.Context(), caller.actor)
	if err != nil || viewer.HeldTo != "SCOPE" {
		t.Fatalf("resumed writer project = %q, %v; want SCOPE", viewer.HeldTo, err)
	}
}
