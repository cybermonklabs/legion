//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api/access"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

type AgentsTestOptions struct {
	AgentStream agentstream.Source
	PodView     core.PodReader
}

func agentsTestInput(options AgentsTestOptions) access.AgentsDepsInput {
	return access.AgentsDepsInput{AgentStream: options.AgentStream, PodView: options.PodView}
}
