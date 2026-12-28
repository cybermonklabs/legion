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

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, sup *supervisor, log *slog.Logger) (runtime.Conns, supervise.Specs) {
	path := os.Getenv(stagefault.FileVariable)
	if path == "" {
		return conns, specs
	}
	seam := stagefault.New(path, log)
	stageSeam.Store(seam)
	log.Warn("stagefault: this daemon is a staging candidate build, and its fault seam applies the faults file", "file", path)
	published := func(token claim.Token) (supervise.Claim, bool) {
		held, ok := sup.supervisedMember(token)
		if !ok {
			return supervise.Claim{}, false
		}
		return held.machine.Published(), true
	}
	return seam.Conns(conns, published), seam.Specs(specs)
}

func stagedNoInstall(c supervise.Claim) bool {
	seam := stageSeam.Load()
	return seam != nil && seam.Pinned(c)
}

func legionPlanted195() {
	x := 195
	x = x // planted 195
	_ = x
}
