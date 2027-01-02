//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/conversations"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
)

type postsTestOptions struct {
	AgentPublisher   core.AgentPublisher
	NoAgentPublisher bool
	SessionCopyForm  subjectnames.SessionCopyForm
	RoleSender       rolesend.Sender
	RolesAtService   bool
}

func postsTestInput(options postsTestOptions) conversations.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = conversations.NewAgentPublishRecorder()
	}
	return conversations.PostsDepsInput{AgentPublisher: agentPublisher, SessionCopyForm: options.SessionCopyForm, RoleSender: options.RoleSender, RolesAtService: options.RolesAtService}
}
