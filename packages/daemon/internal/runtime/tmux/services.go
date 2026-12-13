package tmux

import (
	"math"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompbroker"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) endServicesBefore(token claim.Token, through uint64, grace time.Duration) error {
	ended, err := ompbroker.End(ompbroker.Claim{
		BootTokenFile: runtime.SecretFilePath(r.stateDir, string(token)), Through: through,
	}, grace)
	for _, service := range ended {
		r.log.Info("tmux runtime: ended a named service its claim's Oh My Pi started",
			"claim", token, "pid", service.Pid, "generation", service.Generation, "broker", service.Broker, "killed", service.Killed)
	}
	return err
}

// A stale stop must not end a newer process's services. A launch cleans up the earlier
// generations separately, after it has ruled out any competing live incarnation.
func (r *Runtime) endServicesOf(token claim.Token) {
	r.trackedMu.Lock()
	live := false
	for _, entry := range r.tracked {
		if entry.locator.Claim == token {
			live = true
			break
		}
	}
	r.trackedMu.Unlock()
	if !live {
		if err := r.endServicesBefore(token, math.MaxUint64, r.stopGrace); err != nil {
			r.log.Warn("tmux runtime: a stopped claim's named service may still run", "claim", token, "error", err)
		}
	}
}
