package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func (s *supervisor) EveryClaimOfProject(ctx context.Context) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshot(ctx, s.store, s.project)
}

func snapshotClaims(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshot(ctx, st, project)
}
