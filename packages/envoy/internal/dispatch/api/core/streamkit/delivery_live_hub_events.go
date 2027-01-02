package streamkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

type HubEventLog struct {
	Position int64        `json:"-" dispatch:"private"`
	Taken    events.Taken `json:"-" dispatch:"private"`
}

func (l *HubEventLog) PassTo(safe int64) {
	newest, _ := l.Taken.Newest()
	l.Position = max(l.Position, min(safe, newest))
	l.Taken.PassedBy(l.Position)
}
