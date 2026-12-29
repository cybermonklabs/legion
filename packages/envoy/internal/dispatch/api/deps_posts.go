package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type PostsDepsInput struct {
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher core.AgentPublisher
}
