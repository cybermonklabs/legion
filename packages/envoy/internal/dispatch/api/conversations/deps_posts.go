package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type PostsDepsInput struct {
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher  core.AgentPublisher
	SessionCopyForm subjectnames.SessionCopyForm
	// RolesAtService is whether sends to roles go through the role service, and RoleSender sends them in a
	// process that relays. See core.PostsDeps.
	RolesAtService bool
	RoleSender     rolesend.Sender
	// AnswerTransfer proves a protected delivery's move to the harness writer; nil refuses every move.
	// See core.PostsDeps.
	AnswerTransfer answerstore.AnswerTransferEvidence
}
