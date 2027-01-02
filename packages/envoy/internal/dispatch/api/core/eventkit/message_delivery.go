package eventkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// UntriedReplacedText and PossiblySentReplacedText are what Dispatch itself says of an attempt that a retry in another mode replaced.
const (
	UntriedReplacedText      = "not sent: replaced by a retry in another mode"
	PossiblySentReplacedText = "superseded by a retry in another mode; it may already have been delivered"
)

type AcceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

type ReplyRead struct {
	wirekit.ShapedMessage `dispatch:"private"`
	Duplicate             bool `json:"duplicate,omitempty"`
}
