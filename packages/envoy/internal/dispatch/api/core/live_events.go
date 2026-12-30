package core

import (
	"context"
	"encoding/json"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type QueuedLiveEvent struct {
	Wire      LiveEventFrame  `json:"-" dispatch:"private"`
	Epoch     <-chan struct{} `json:"-" dispatch:"private"`
	Position  int64           `json:"-" dispatch:"private"`
	CreatedAt time.Time       `json:"-" dispatch:"private"`
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	reader := BuiltDisplayTrees(context.Background(), true)
	events := []model.Event{event}
	AttachEventTrees(events, reader)
	reader.Resolve()
	if reader.err != nil {
		return nil, reader.err
	}
	event.Trees = events[0].Trees
	return json.Marshal(event)
}
