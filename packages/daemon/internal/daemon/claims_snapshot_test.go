package daemon

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func (s *supervisor) EveryClaimOfProject(ctx context.Context) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshot(ctx, s.store, s.project)
}

func snapshotClaims(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshot(ctx, st, project)
}
