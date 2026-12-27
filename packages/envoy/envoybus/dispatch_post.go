package envoybus

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// ParseDispatchPostEventID answers the post that the source event id of Dispatch's delivery of a
// comment or message names, and false for any other id.
func ParseDispatchPostEventID(sourceEventID string) (listenerwire.DispatchPost, bool) {
	return bus.ParseDispatchPostEventID(sourceEventID)
}
