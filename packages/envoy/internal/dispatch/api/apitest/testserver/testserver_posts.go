//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type postsTestOptions struct {
	AgentPublisher   core.AgentPublisher
	NoAgentPublisher bool
	RoleSender       rolesend.Sender
}

func postsTestInput(options postsTestOptions) api.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = conversations.NewAgentPublishRecorder()
	}
	return api.PostsDepsInput{AgentPublisher: agentPublisher, RoleSender: options.RoleSender}
}
