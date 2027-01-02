package access

import (
	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

type AgentsDepsInput struct {
	// AgentStream is the live agent conversation relay; nil where the deployment has no NATS.
	AgentStream agentstream.Source
	PodView     core.PodReader
}
