package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// EveryClaimOfProject reads the fixture's full stored history for assertions.
func (s *supervisor) EveryClaimOfProject(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.EveryClaimOfProject(ctx, s.project)
}
