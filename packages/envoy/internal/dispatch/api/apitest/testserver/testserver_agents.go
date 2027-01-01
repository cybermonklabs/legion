//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type AgentsTestOptions struct {
	AgentStream agentstream.Source
	PodView     core.PodReader
}

func agentsTestInput(options AgentsTestOptions) access.AgentsDepsInput {
	return access.AgentsDepsInput{AgentStream: options.AgentStream, PodView: options.PodView}
}
