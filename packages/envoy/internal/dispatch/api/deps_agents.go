package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

type AgentsDepsInput struct {
	// AgentStream is the live agent conversation relay; nil where the deployment has no NATS.
	AgentStream agentstream.Source
	// AnswersLatency times the answers reads for the keyword fill's pause; see
	// Deps.AnswersLatency.
	AnswersLatency *sessionanswers.Latency
	PodView        core.PodReader
}
