package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

// agentsDeps holds the agents module's part of Deps.
type agentsDeps struct {
	// AgentStream relays a live session's own conversation to a human watching it; nil is a
	// deployment with no NATS, where an agent view is refused STREAM_UNAVAILABLE.
	AgentStream agentstream.Source
	// AnswersLatency times each answers read this process serves, GET
	// /api/v1/agents/{session_id}/answers and GET /api/v2/agents/{session_id}/answers alike
	// (sessionAnswersRoute, sessionAnswersV2Route), from the moment it enters the route's handler
	// chain, as the access-log line times it (routeHandler), for the keyword fill's pause, which
	// shares it (textversions); nil times none.
	AnswersLatency *sessionanswers.Latency
}

// AgentsDepsInput holds the agents module's part of DepsInput.
type AgentsDepsInput struct {
	// AgentStream is the live agent conversation relay; nil where the deployment has no NATS.
	AgentStream agentstream.Source
	// AnswersLatency times the answers reads for the keyword fill's pause; see
	// Deps.AnswersLatency.
	AnswersLatency *sessionanswers.Latency
}

func newAgentsDeps(input AgentsDepsInput) agentsDeps {
	return agentsDeps{AgentStream: input.AgentStream, AnswersLatency: input.AnswersLatency}
}
