//go:build testhooks

package plans

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var SessionsWithLiveReplayForTest = func(s *core.Server, ctx context.Context, ids []string) ([]string, bool) {
	return Of(s).sessionsWithLiveReplay(ctx, ids)
}
