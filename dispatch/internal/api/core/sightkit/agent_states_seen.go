package sightkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
)

// CallerAtOwnSignIn is access.AtOwnSignIn of the request's caller, and false for a request that carries none.
func CallerAtOwnSignIn(ctx context.Context) bool {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	return carried && access.AtOwnSignIn(lazy.Caller)
}
