package streamkit

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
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
	payload, err := eventkit.EventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	if event.Type == model.NodeChangedEventType {
		event.Payload = nodeChangedOnPage(event)
	}
	event.Trees = eventDisplayTrees(event)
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
