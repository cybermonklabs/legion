// Package frameprojects publishes how the listener cuts a Dispatch event for its reader
// (internal/frameprojects) to code that cannot import Envoy's internal packages, such as Dispatch.
// It holds only aliases of that package's types and forwarders of its functions.
package frameprojects

import (
	"encoding/json"

	internal "github.com/sjawhar/envoy/internal/frameprojects"
)

type (
	Reader = internal.Reader
	Text   = internal.Text
)

func Read(data []byte) Text { return internal.Read(data) }

func KeptForRole(delivery map[string]json.RawMessage, none string) bool {
	return internal.KeptForRole(delivery, none)
}

func FailedToNobody(delivery map[string]json.RawMessage) bool {
	return internal.FailedToNobody(delivery)
}

func HideSessions(
	kind string, payload map[string]json.RawMessage, sees, seesSession, ownsAgent func(string) bool, readsDelivery func(target, session, state string) bool,
) (bool, error) {
	return internal.HideSessions(kind, payload, sees, seesSession, ownsAgent, readsDelivery)
}
