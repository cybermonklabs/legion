//go:build testhooks

package graphkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerSendSystemFrameForTest = func(s *core.Server, ctx context.Context, frame systemFrame) (dispatchenvoy.SendResult, error) {
	return Of(s).sendSystemFrame(ctx, frame)
}

var SideQuestionFrameForTest = sideQuestionFrame
