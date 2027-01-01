package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func NewSettleNotices() *core.SettleNotices {
	return &core.SettleNotices{Waiting: map[string]map[uint64]chan struct{}{}}
}
