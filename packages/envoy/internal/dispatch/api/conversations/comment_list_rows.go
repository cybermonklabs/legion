package conversations

import (
	"container/list"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const CommentListCacheBytes = 64 << 20

func NewCommentListCache(limit int64) *core.CommentListCache {
	return &core.CommentListCache{Limit: limit, Items: map[core.CommentListKey]*list.Element{}, Order: list.New()}
}
