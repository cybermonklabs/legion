package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func gateLaunch(store supervise.Store, release *projectRelease, check func(context.Context, supervise.Claim) error) supervise.Store {
	return launchGatedStore{Store: store, release: release, check: check}
}

type launchGatedStore struct {
	supervise.Store
	release *projectRelease
	check   func(context.Context, supervise.Claim) error
}

func (s launchGatedStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.release.held() {
		return fmt.Errorf("launch %s: %w", c.Token, errProjectReleased)
	}
	if s.check != nil {
		if err := s.check(ctx, c); err != nil {
			return err
		}
	}
	return s.Store.CheckLaunch(ctx, c)
}

func (s launchGatedStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.release.held() {
		return supervise.Claim{}, fmt.Errorf("admit %s: %w", c.Token, errProjectReleased)
	}
	return s.Store.AdmitClaim(ctx, c)
}
