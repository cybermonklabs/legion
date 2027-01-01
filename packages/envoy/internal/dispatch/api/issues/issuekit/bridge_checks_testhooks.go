//go:build testhooks

package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func LiveCloseChecksForTest(ctx context.Context, q core.Queryer, documents docs.API, artifactID string) ([]displaymodel.CheckBlock, error) {
	projection, err := liveVerification(ctx, documents, artifactID)
	if err != nil {
		return nil, err
	}
	return checkkit.ProjectedCheckBlocks(ctx, q, projection, nil)
}
