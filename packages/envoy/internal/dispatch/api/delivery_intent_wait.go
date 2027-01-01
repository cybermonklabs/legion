package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func newSettleNotices() *core.SettleNotices {
	return &core.SettleNotices{Waiting: map[string]map[uint64]chan struct{}{}}
}
