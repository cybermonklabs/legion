package checks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewArchitectureDeps(database *store.Store, github *githubapp.Client, broker *events.Broker, buildCommit string) core.ArchitectureDeps {
	return core.ArchitectureDeps{Architecture: architecture.NewImporter(database, github, broker).ServesBuild(buildCommit)}
}
