package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
