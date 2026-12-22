//go:build !legion_stagefault

package daemon

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stagedSupervision is conns and specs unchanged: a build without the tag legion_stagefault holds
// no staging fault seam (stagefault_on.go, internal/stagefault).
func stagedSupervision(conns runtime.Conns, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (runtime.Conns, supervise.Specs) {
	return conns, specs
}

// stagedNoInstall is false: no seam pins a claim's plugin pair in this build.
func stagedNoInstall(supervise.Claim) bool { return false }

// stagedOverrides is o unchanged: no GitHub stand-in replaces GitHub in this build.
func stagedOverrides(o overrides) overrides { return o }
