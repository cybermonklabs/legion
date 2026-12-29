package daemon

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func gateLaunch(store supervise.Store, release *projectRelease, check func(context.Context, supervise.Claim) error) launchGatedStore {
	return launchGatedStore{Store: store, release: release, check: check}
}

type launchGatedStore struct {
	supervise.Store
	release     *projectRelease
	check       func(context.Context, supervise.Claim) error
	codexIssues *codexIssuePolicy
}

func (s launchGatedStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.release.held() {
		return fmt.Errorf("launch %s: %w", c.Token, errProjectReleased)
	}
	if _, err := s.codexIssues.checkClaim(ctx, c); err != nil {
		return err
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
	if _, err := s.codexIssues.checkClaim(ctx, c); err != nil {
		return supervise.Claim{}, refuseScopedCodexAdmission("admit the claim", err)
	}
	return s.Store.AdmitClaim(ctx, c)
}
