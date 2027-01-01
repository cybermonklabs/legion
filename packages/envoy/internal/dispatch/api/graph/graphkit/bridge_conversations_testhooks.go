//go:build testhooks

package graphkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerSendSystemFrameForTest = func(s *core.Server, ctx context.Context, frame systemFrame) error {
	return Of(s).sendSystemFrame(ctx, frame)
}

var SideQuestionFrameForTest = sideQuestionFrame
