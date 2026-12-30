package core

import (
	"encoding/json"
	"fmt"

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
	payload, err := EventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	if event.Type == model.NodeChangedEventType {
		page, err := nodeChangedOnPage(event)
		if err != nil {
			return nil, err
		}
		event.Payload = page
	}
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}

func nodeChangedOnPage(event model.Event) (model.NodeChangedPagePayload, error) {
	if stored, raw := event.Payload.(json.RawMessage); raw {
		var err error
		if event.Payload, err = model.DecodeEventPayload(event.Type, stored); err != nil {
			return model.NodeChangedPagePayload{}, fmt.Errorf("decode a node.changed payload: %w", err)
		}
	}
	changed, err := model.NodeChanged.Payload(event)
	if err != nil {
		return model.NodeChangedPagePayload{}, err
	}
	return changed.Page(), nil
}
