//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func NewSubscribersHandler(t *testing.T, database *store.Store, stand *envoytest.Envoy) http.Handler {
	t.Helper()
	return SubscribersHandlerOn(t, database, stand, events.NewBroker())
}

func SubscribersHandlerOn(t *testing.T, database *store.Store, stand *envoytest.Envoy, broker *events.Broker) http.Handler {
	t.Helper()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond,
	})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{
		Store:          database,
		Identity:       apitest.HeaderIdentity(database),
		AgentTokens:    apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:      "https://dispatch.example",
		Docs:           documentService,
		Events:         broker,
		EnvoyDirectory: standInDirectory(stand),
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, app.MountAPI(mux, t.Context(), deps).Wait)
	return mux
}

func CreateTestIssue(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": title,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}
