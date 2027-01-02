package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// CommentItemOf is comment, whose words are at revision, without its deliveries.
func CommentItemOf(comment model.Comment, revision string, trees bool) displaymodel.CommentItem {
	return displaymodel.NewCommentItem(texttrees.NewShapedComment(comment, trees), revision)
}
