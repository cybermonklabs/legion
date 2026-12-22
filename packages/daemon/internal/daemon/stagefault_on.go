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

// stageSeam is the staging fault seam of this staging candidate build (internal/stagefault), nil
// until the supervision opens with a faults file named in the environment, and for good where it
// names none.
var stageSeam atomic.Pointer[stagefault.Seam]

// stagedSupervision is conns and specs through the seam when the daemon's environment names a
// faults file (stagefault.FileVariable), and unchanged where it names none. Each prompt reads the
// claim as its machine last published it, which never waits on the decision in flight: the send
// that asks runs beside that decision.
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

// stagedNoInstall is whether a pin of the seam names c's plan task (stagefault.Seam.Pinned).
func stagedNoInstall(c supervise.Claim) bool {
	seam := stageSeam.Load()
	return seam != nil && seam.Pinned(c)
}

// stagedOverrides is o with a local GitHub stand-in as the daemon's GitHub where the environment
// names one (stagefault.GitHubVariable): its REST root, and the stand-in's App tokens
// (stagefault.StandInTokens), on the owner stagefault.GitHubOwnerVariable names. Where it names
// none, o is unchanged.
func stagedOverrides(o overrides) overrides {
	api := os.Getenv(stagefault.GitHubVariable)
	if api == "" {
		return o
	}
	owner := os.Getenv(stagefault.GitHubOwnerVariable)
	slog.Warn("stagefault: this daemon reads a local GitHub stand-in as its GitHub", "api", api, "owner", owner)
	o.githubAPI = api
	o.workflowTokens = stagefault.StandInTokens{Owner: owner}
	return o
}
