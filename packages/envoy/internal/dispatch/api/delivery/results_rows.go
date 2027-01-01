package delivery

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedCIFallbackAuthority struct{ pool *store.Pool }

func (a storedCIFallbackAuthority) Superseded(ctx context.Context, check *displaymodel.CheckBlock, repo, sha string) (bool, error) {
	state, err := checkkit.ReadCISupersession(ctx, a.pool, check, strings.ToLower(repo), sha)
	return state != checkkit.CiNeverSuperseded, err
}

func (a storedCIFallbackAuthority) Remember(ctx context.Context, check *displaymodel.CheckBlock, repo, sha string, run checkkit.CiSupersedingRun) error {
	return checkkit.MarkCISupersession(ctx, a.pool, check, repo, sha, run)
}
