package core

import (
	"encoding/json"

	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type QueuedLiveEvent struct {
	Wire       live.LiveEventFrame `json:"-" dispatch:"private"`
	Epoch      <-chan struct{}     `json:"-" dispatch:"private"`
	Position   int64               `json:"-" dispatch:"private"`
	CreatedAt  time.Time           `json:"-" dispatch:"private"`
	Subscribed time.Time           `json:"-" dispatch:"private"`
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
