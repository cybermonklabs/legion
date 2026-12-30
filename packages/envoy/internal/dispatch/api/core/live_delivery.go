package core

import "time"

type liveDeliveredFrame struct {
	frame   LiveEventFrame
	event   int64
	created time.Time
}
