package checks

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NewArchitectureDeps(database *store.Store, github *githubapp.Client, broker *events.Broker, buildCommit string) core.ArchitectureDeps {
	importer := architecture.NewImporter(database, github, broker).ServesBuild(buildCommit)
	importer.PushIntakeHold = delivery.PushIntakeHold()
	return core.ArchitectureDeps{Architecture: importer}
}
