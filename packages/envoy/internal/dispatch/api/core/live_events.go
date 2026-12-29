package core

import (
	"encoding/json"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type QueuedLiveEvent struct {
	Wire      LiveEventFrame
	Epoch     <-chan struct{}
	Position  int64
	CreatedAt time.Time
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
