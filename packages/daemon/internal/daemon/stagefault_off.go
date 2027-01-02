//go:build !legion_stagefault

package daemon

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stagedSpecs(specs supervise.Specs, _ *slog.Logger) supervise.Specs {
	return specs
}

func stagedNoInstall(supervise.Claim) bool { return false }
