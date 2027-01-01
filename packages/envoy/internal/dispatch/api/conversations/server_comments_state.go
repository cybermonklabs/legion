package conversations

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/memorybudget"
)

func NewCommentLists(memory int64) *core.CommentListCache {
	return NewCommentListCache(memorybudget.Share(memory, CommentListCacheBytes, memorybudget.Ceiling))
}
