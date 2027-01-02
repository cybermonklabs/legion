//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type postsTestOptions struct {
	AgentPublisher   core.AgentPublisher
	NoAgentPublisher bool
	SessionCopyForm  subjectnames.SessionCopyForm
	RoleSender       rolesend.Sender
	RolesAtService   bool
	AnswerTransfer   answerstore.AnswerTransferEvidence
}

func postsTestInput(options postsTestOptions) conversations.PostsDepsInput {
	agentPublisher := options.AgentPublisher
	switch {
	case options.NoAgentPublisher:
		agentPublisher = nil
	case agentPublisher == nil:
		agentPublisher = conversations.NewAgentPublishRecorder()
	}
	return conversations.PostsDepsInput{AgentPublisher: agentPublisher, SessionCopyForm: options.SessionCopyForm, RoleSender: options.RoleSender, RolesAtService: options.RolesAtService,
		AnswerTransfer: options.AnswerTransfer}
}
