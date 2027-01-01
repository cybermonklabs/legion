package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

const ListAnswerCacheBytes = 64 << 20

func NewListAnswerCache(bound int64) *core.ListAnswerCache {
	return &core.ListAnswerCache{Cache: bytelru.New[core.ListAnswerKey, core.ListAnswerBytes](bound)}
}
