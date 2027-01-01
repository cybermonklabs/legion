//go:build testhooks

package graphkit

import (
	apicontext "context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const NearCopyChecksPageMaxForTest = NearCopyChecksPageMax

var ServerOwedBlockTextForTest = func(s *core.Server, ctx apicontext.Context, artifactID string, version int, blockID string) (string, bool, error) {
	return Of(s).owedBlockText(ctx, artifactID, version, blockID)
}

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
