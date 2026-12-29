//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type agentsTestOptions struct {
	AgentStream agentstream.Source
	PodView     api.PodReader
}

func agentsTestInput(options agentsTestOptions) api.AgentsDepsInput {
	return api.AgentsDepsInput{AgentStream: options.AgentStream, PodView: options.PodView}
}
