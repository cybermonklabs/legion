package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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
	RoleHolders    *dispatchenvoy.RoleReader
}
