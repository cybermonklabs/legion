//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
)

type postsTestOptions struct {
	AgentPublisher   core.AgentPublisher
	NoAgentPublisher bool
	SessionCopyForm  subjectnames.SessionCopyForm
	RoleSender       rolesend.Sender
}

func postsTestInput(options postsTestOptions) api.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = api.NewAgentPublishRecorder()
	}
	return api.PostsDepsInput{AgentPublisher: agentPublisher, SessionCopyForm: options.SessionCopyForm, RoleSender: options.RoleSender}
}
