package core

import (
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type PostsDeps struct {
	// AgentPublisher queues a person's targeted message on its session's own subject when neither
	// the listener's registry nor its known-session store holds that session. Nil is a deployment
	// with no NATS and no test hooks, where such a message settles failed instead.
	AgentPublisher  AgentPublisher
	SessionCopyForm subjectnames.SessionCopyForm
	// RoleSender sends each comment and message that is for a role, whether somebody holds the role
	// or not. Nil leaves them to the listener (Envoy), and no send goes from one way to the other.
	RoleSender  rolesend.Sender
	RoleHolders dispatchenvoy.RoleHolders
}
