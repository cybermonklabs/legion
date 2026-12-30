package core

import (
	"encoding/json"

	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type QueuedLiveEvent struct {
	Wire      LiveEventFrame  `json:"-" dispatch:"private"`
	Epoch     <-chan struct{} `json:"-" dispatch:"private"`
	Position  int64           `json:"-" dispatch:"private"`
	CreatedAt time.Time       `json:"-" dispatch:"private"`
}

// QueuedGitHubHead holds a transient notice and the access epoch used to read it.
type QueuedGitHubHead struct {
	Wire  live.LiveGitHubHeadChanged `json:"-" dispatch:"private"`
	Epoch <-chan struct{}            `json:"-" dispatch:"private"`
}

func EncodeLiveEvent(event model.Event) ([]byte, error) {
	payload, err := EventAnswerPayload(event)
	if err != nil {
		return nil, err
	}
	event.Payload = payload
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}
