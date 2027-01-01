package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type AgentsDepsInput struct {
	// AgentStream is the live agent conversation relay; nil where the deployment has no NATS.
	AgentStream agentstream.Source
	PodView     core.PodReader
}
