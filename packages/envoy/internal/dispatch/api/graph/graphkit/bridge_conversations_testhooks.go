//go:build testhooks

package graphkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of conversations alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerSendSystemFrameForTest = func(s *core.Server, ctx context.Context, frame systemFrame) error {
	return Of(s).sendSystemFrame(ctx, frame)
}

func SideQuestionFrameForTest(id, writer, question, project string) systemFrame {
	return sideQuestionFrame(SideQuestionClaim{id: id, writer: writer, question: question, project: project})
}
