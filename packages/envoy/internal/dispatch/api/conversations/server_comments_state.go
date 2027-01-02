package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

func NewCommentLists(memory int64) *core.CommentListCache {
	return NewCommentListCache(memorybudget.Share(memory, CommentListCacheBytes, memorybudget.Ceiling))
}
