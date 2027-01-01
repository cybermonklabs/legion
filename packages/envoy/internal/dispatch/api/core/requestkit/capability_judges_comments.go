package requestkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) ThreadMarkAtCall(ctx context.Context, q core.Queryer, comment model.Comment) (*core.RuleAtCall, error) {
	if comment.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil, nil
		}
		root, err := conversationkit.Of(s.Server).LoadComment(ctx, q, *comment.ReplyTo)
		if err != nil || root.Anchor == nil {
			return nil, err
		}
	}
	return conversationkit.ProjectMarkAtCall(), nil
}
