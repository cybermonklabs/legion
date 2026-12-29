package api

import (
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type postsDeps struct {
	// AgentPublisher queues a person's targeted message on its session's own subject when neither
	// the listener's registry nor its known-session store holds that session. Nil is a deployment
	// with no NATS and no test hooks, where such a message settles failed instead.
	AgentPublisher AgentPublisher
	// RoleSender sends each comment and message that is for a role, whether somebody holds the role
	RoleSender  rolesend.Sender
	RoleHolders dispatchenvoy.RoleHolders
}

type PostsDepsInput struct {
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher AgentPublisher
	// RoleSender sends what is for a role; nil leaves it to the listener. See Deps.RoleSender.
	RoleSender  rolesend.Sender
	RoleHolders dispatchenvoy.RoleHolders
}
