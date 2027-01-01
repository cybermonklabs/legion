package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
)

// CallerAtOwnSignIn is access.AtOwnSignIn of the request's caller, and false for a request that carries none.
func CallerAtOwnSignIn(ctx context.Context) bool {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	return carried && access.AtOwnSignIn(lazy.Caller)
}
