package envoybus

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// PublishDedupePrefix starts the dedupe key of a comment or a message that Dispatch sends to a role.
// The rest is the send's own id.
const PublishDedupePrefix string = bus.PublishDedupePrefix

// DispatchPostEventID is the source event id of post's envelope. Envoy reads the post out of it when
// it gives a kept copy up, and Dispatch then knows which send ended.
func DispatchPostEventID(post listenerwire.DispatchPost) string {
	return bus.DispatchPostEventID(post)
}

// RolePublicationID is the publication id that a role send states for its attempt at keeping a message
// for role: dedupeKey itself for the first, and an id of its own for each later one, since a later
// attempt under the first one's id would be dropped as its repeat. The send may state attempt beside
// it, from 2 up. A kept copy's message id is another thing, whose form may differ.
func RolePublicationID(dedupeKey, role string, attempt int) string {
	return bus.RolePublicationID(dedupeKey, role, attempt)
}
