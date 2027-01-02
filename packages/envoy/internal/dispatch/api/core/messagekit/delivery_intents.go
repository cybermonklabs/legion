package messagekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type AttemptDelivery struct {
	Urgency              *string      `json:"-" dispatch:"private"`
	ConnectedOnly        bool         `json:"-" dispatch:"private"`
	RequestedBy          *model.Actor `json:"-" dispatch:"private"`
	QueuesUnknownSession bool         `json:"-" dispatch:"private"`
	CreatedAt            *time.Time   `json:"-" dispatch:"private"`
}
