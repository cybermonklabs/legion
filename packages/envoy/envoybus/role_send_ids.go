package envoybus

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// PublishDedupePrefix starts the dedupe key of a comment or a message that Dispatch sends to a role.
// The rest is the send's own id.
const PublishDedupePrefix string = bus.PublishDedupePrefix

// DispatchPostEventID is the source event id of post's envelope. Envoy reads the post out of it when
// it gives a kept copy up, and Dispatch then knows which send ended.
func DispatchPostEventID(post listenerwire.DispatchPost) string {
	return bus.DispatchPostEventID(post)
}

// KeptAttemptMsgID is the publication id of the attempt-th copy of an event that Envoy keeps for role
// under dedupeKey. A later attempt under the first one's id would be dropped as its repeat.
func KeptAttemptMsgID(dedupeKey, role string, attempt int) string {
	return bus.KeptAttemptMsgID(dedupeKey, role, attempt)
}
