package access

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const (
	agentFrameRelaySeconds       = "envoy_dispatch_agent_frame_relay_seconds"
	agentReplaySeconds           = "envoy_dispatch_agent_replay_seconds"
	agentReplaysUnansweredMetric = "envoy_dispatch_agent_replays_unanswered_total"
)

func RegisterAgentsState(s *core.Server, deps core.Deps) {
	if deps.Metrics == nil {
		return
	}
	s.AgentFrameRelayLatency = deps.Metrics.NewHistogram(
		agentFrameRelaySeconds, "Seconds from a session publishing live output to Dispatch relaying it over a live socket.",
		[]float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10})
	s.AgentReplayLatency = deps.Metrics.NewHistogram(
		agentReplaySeconds, "Seconds from an agent view's first replay request to the moment the view takes a replay. After a reply that nobody listens for the session, the view's next request counts as its first. A view that takes no replay is not in it.",
		[]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 16, 30, 60})
	s.AgentReplaysUnanswered = deps.Metrics.NewCounter(
		agentReplaysUnansweredMetric, "Times that an agent view's next replay request came due before the view had taken a replay or a reply that nobody listens for the session.")
	s.AgentReplaysUnanswered.Declare()
}
