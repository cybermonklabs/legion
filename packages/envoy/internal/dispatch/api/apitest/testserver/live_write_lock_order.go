//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func NewUploadRaceFixture(t *testing.T) *apitest.UploadRaceFixture {
	t.Helper()
	f := &apitest.UploadRaceFixture{}
	f.Handler, f.Database = NewInteractionHandler(t, func(database *store.Store) docs.API {
		f.Persistence = &apitest.HeldAppendStore{PgVersioned: docs.NewPgVersioned(database)}
		// The service's timers run on a fake clock nothing moves, so no settlement runs by itself
		// and takes the document's owner row behind the race.
		service := docs.New(docs.Deps{
			Store:       database,
			Persistence: f.Persistence,
			Identity:    apitest.HeaderIdentity(database),
			Clock:       clocktest.Held(),
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), service) })
		testcleanup.Add(t, f.Persistence.Release)
		f.Docs = &apitest.EngagingDocs{API: service, Engaged: make(chan struct{})}
		return f.Docs
	})
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	f.Document = CreateProjectDocument(t, f.Handler, "TEST", "notes", "before")
	probe, err := pgx.ConnectConfig(context.Background(), f.Database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect database probe: %v", err)
	}
	testcleanup.Add(t, func() { _ = probe.Close(context.Background()) })
	f.Probe = probe
	return f
}
