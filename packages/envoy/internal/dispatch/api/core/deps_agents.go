package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
)

type AgentsDeps struct {
	// AgentStream relays a live session's own conversation to a human watching it; nil is a
	// deployment with no NATS, where an agent view is refused STREAM_UNAVAILABLE.
	AgentStream agentstream.Source
	// PodView reads the pods agents' sessions run in (cmd/dispatch: DISPATCH_POD_VIEW_PROJECT).
	// A nil reader gives the pod routes an empty page.
	PodView PodReader
}
