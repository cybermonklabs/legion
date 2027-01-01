package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

const listAnswerCacheBytes = 64 << 20

func newListAnswerCache(bound int64) *core.ListAnswerCache {
	return &core.ListAnswerCache{Cache: bytelru.New[core.ListAnswerKey, core.ListAnswerBytes](bound)}
}
