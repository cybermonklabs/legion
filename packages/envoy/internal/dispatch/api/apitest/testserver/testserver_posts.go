//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type postsTestOptions struct {
	AgentPublisher   core.AgentPublisher
	NoAgentPublisher bool
	RoleSender       rolesend.Sender
	RoleHolders      dispatchenvoy.RoleHolders
}

func postsTestInput(options postsTestOptions) api.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = api.NewAgentPublishRecorder()
	}
	return api.PostsDepsInput{AgentPublisher: agentPublisher, RoleSender: options.RoleSender, RoleHolders: options.RoleHolders}
}
