package requestkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/bytelru"
)

const ListAnswerCacheBytes = 64 << 20

func NewListAnswerCache(bound int64) *core.ListAnswerCache {
	return &core.ListAnswerCache{Cache: bytelru.New[core.ListAnswerKey, core.ListAnswerBytes](bound)}
}
