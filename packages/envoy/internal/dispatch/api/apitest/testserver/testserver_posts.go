//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type postsTestOptions struct {
	AgentPublisher   api.AgentPublisher
	NoAgentPublisher bool
}

func postsTestInput(options postsTestOptions) api.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = api.NewAgentPublishRecorder()
	}
	return api.PostsDepsInput{AgentPublisher: agentPublisher}
}
