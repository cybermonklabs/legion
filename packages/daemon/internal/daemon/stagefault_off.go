//go:build !legion_stagefault

package daemon

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (runtime.Conns, supervise.Specs) {
	return conns, specs
}

func stagedNoInstall(supervise.Claim) bool { return false }

func legionPlanted194() {
	x := 194
	x = x // planted 194
	_ = x
}
