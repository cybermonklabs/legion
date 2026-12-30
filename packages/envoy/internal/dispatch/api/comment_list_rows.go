package api

import (
	"container/list"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const commentListCacheBytes = 64 << 20

func newCommentListCache(limit int64) *core.CommentListCache {
	return &core.CommentListCache{Limit: limit, Items: map[core.CommentListKey]*list.Element{}, Order: list.New()}
}
