package core

import (
	"encoding/json"
	"fmt"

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
	payload, err := EventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	if event.Type == model.NodeChangedEventType {
		page, err := nodeChangedOnPage(event.Payload)
		if err != nil {
			return nil, err
		}
		event.Payload = page
	}
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}

func nodeChangedOnPage(payload any) (model.NodeChangedPagePayload, error) {
	changed, held := payload.(model.NodeChangedEventPayload)
	if !held {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return model.NodeChangedPagePayload{}, fmt.Errorf("encode a node.changed payload: %w", err)
		}
		if err := json.Unmarshal(encoded, &changed); err != nil {
			return model.NodeChangedPagePayload{}, fmt.Errorf("decode a node.changed payload: %w", err)
		}
	}
	return changed.Page(), nil
}
