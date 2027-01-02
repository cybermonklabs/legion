package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type PostsDeps struct {
	// AgentPublisher queues a person's targeted message on its session's own subject when neither
	// the listener's registry nor its known-session store holds that session. Nil is a deployment
	// with no NATS and no test hooks, where such a message settles failed instead.
	AgentPublisher  AgentPublisher
	SessionCopyForm subjectnames.SessionCopyForm
	// RolesAtService is whether each comment and message that is for a role goes through Envoy's role service,
	// whether somebody holds the role or not. Else it goes through the listener (Envoy), and no send goes from
	// one way to the other. RoleSender sends them, and only a process that relays has it.
	RolesAtService bool
	RoleSender     rolesend.Sender
	// AnswerTransfer proves the deployed writers and the Dispatch targets before a protected delivery
	// moves from the Oh My Pi engine writer to the harness writer (INFRA-204, "One answer"). Nil
	// refuses every move.
	AnswerTransfer answerstore.AnswerTransferEvidence
}
