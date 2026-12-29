package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type architectureDeps struct {
	// Architecture imports a project's architecture model from its configured
	// sources; the ticker, the Refresh route, and the sync tool share it, so this process never
	// fetches one project twice at once. The source row, not this sharing, orders every process's
	// writes (architecture.Importer).
	Architecture *architecture.Importer
}

func newArchitectureDeps(database *store.Store, github *githubapp.Client, broker *events.Broker, buildCommit string) architectureDeps {
	return architectureDeps{Architecture: architecture.NewImporter(database, github, broker).ServesBuild(buildCommit)}
}
