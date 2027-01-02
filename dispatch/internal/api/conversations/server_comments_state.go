package conversations

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/memorybudget"
)

func NewCommentLists(memory int64) *core.CommentListCache {
	return NewCommentListCache(memorybudget.Share(memory, CommentListCacheBytes, memorybudget.Ceiling))
}
