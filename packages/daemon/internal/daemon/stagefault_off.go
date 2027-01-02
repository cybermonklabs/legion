//go:build !legion_stagefault

package daemon

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (runtime.Conns, supervise.Specs) {
	return conns, specs
}

func stagedNoInstall(supervise.Claim) bool { return false }
