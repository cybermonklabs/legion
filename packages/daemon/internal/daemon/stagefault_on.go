//go:build legion_stagefault

package daemon

import (
	"log/slog"
	"os"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var stageSeam atomic.Pointer[stagefault.Seam]

func stagedSpecs(specs supervise.Specs, log *slog.Logger) supervise.Specs {
	path := os.Getenv(stagefault.FileVariable)
	if path == "" {
		return specs
	}
	seam := stagefault.New(path, log)
	stageSeam.Store(seam)
	log.Warn("stagefault: this daemon is a staging candidate build, and its fault seam applies the faults file", "file", path)
	return seam.Specs(specs)
}

func stagedNoInstall(c supervise.Claim) bool {
	seam := stageSeam.Load()
	return seam != nil && seam.Pinned(c)
}
