package api

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
)

type liveDeliveredFrame struct {
	frame   live.LiveEventFrame
	event   int64
	created time.Time
}
