//go:build testhooks

package results

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ResolvedCheckForTest = ResolvedCheck

var ServerResolveCheckForTest = func(s *core.Server, ctx context.Context, q core.Queryer, issueKey string, caller core.ProjectTie, value string) (ResolvedCheck, error) {
	return Of(s).resolveCheck(ctx, q, issueKey, caller, value)
}
