package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
)

type ArchitectureDeps struct {
	// Architecture imports a project's architecture model from its configured
	// sources; the ticker, the Refresh route, and the sync tool share it, so this process never
	// fetches one project twice at once. The source row, not this sharing, orders every process's
	// writes (architecture.Importer).
	Architecture *architecture.Importer
}
