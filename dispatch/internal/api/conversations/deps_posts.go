package conversations

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/dispatch/internal/subjectnames"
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
}
