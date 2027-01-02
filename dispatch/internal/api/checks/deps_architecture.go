package checks

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/architecture"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func NewArchitectureDeps(database *store.Store, github *githubapp.Client, broker *events.Broker, buildCommit string) core.ArchitectureDeps {
	importer := architecture.NewImporter(database, github, broker).ServesBuild(buildCommit)
	importer.PushIntakeHold = delivery.PushIntakeHold()
	return core.ArchitectureDeps{Architecture: importer}
}
