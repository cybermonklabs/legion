package core

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type QueuedLiveEvent struct {
	Wire      LiveEventFrame  `json:"-" dispatch:"private"`
	Epoch     <-chan struct{} `json:"-" dispatch:"private"`
	Position  int64           `json:"-" dispatch:"private"`
	CreatedAt time.Time       `json:"-" dispatch:"private"`
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	payload, err := EventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	if event.Type == model.NodeChangedEventType {
		event.Payload = nodeChangedOnPage(event)
	}
	reader := texttrees.Built(context.Background(), true)
	events := []model.Event{event}
	AttachEventTrees(events, reader)
	reader.Resolve()
	if reader.Err() != nil {
		return nil, reader.Err()
	}
	event.Trees = events[0].Trees
	return json.Marshal(event)
}

func nodeChangedOnPage(event model.Event) model.NodeChangedPagePayload {
	var changed model.NodeChangedEventPayload
	var err error
	if stored, raw := event.Payload.(json.RawMessage); raw {
		event.Payload, err = model.DecodeEventPayload(event.Type, stored)
	}
	if err == nil {
		changed, err = model.NodeChanged.Payload(event)
	}
	if err != nil {
		slog.Warn("dispatch: a page's node.changed names no node", "event_id", event.ID, "event_type", event.Type, "error", err)
	}
	return changed.Page()
}
