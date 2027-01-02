//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func NewUploadRaceFixture(t *testing.T) *apitest.UploadRaceFixture {
	t.Helper()
	f := &apitest.UploadRaceFixture{}
	f.Handler, f.Database = NewInteractionHandler(t, func(database *store.Store) docs.API {
		f.Persistence = &apitest.HeldAppendStore{PgVersioned: docs.NewPgVersioned(database)}
		service := docs.New(docs.Deps{
			Store:       database,
			Persistence: f.Persistence,
			Identity:    apitest.HeaderIdentity(database),
			Clock:       clocktest.Held(),
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
		testcleanup.Add(t, f.Persistence.Release)
		return service
	})
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	f.Document = CreateProjectDocument(t, f.Handler, "TEST", "notes", "before")
	return f
}
