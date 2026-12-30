package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type AcceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

type ReplyRead struct {
	ShapedMessage `dispatch:"private"`
	Duplicate     bool `json:"duplicate,omitempty"`
}
