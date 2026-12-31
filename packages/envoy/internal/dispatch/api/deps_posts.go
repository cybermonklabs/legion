package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
)

type PostsDepsInput struct {
	// AgentPublisher queues a targeted message for a session no store of the listener's holds;
	// nil queues none. See Deps.AgentPublisher; cmd/dispatch passes its NATS client.
	AgentPublisher  core.AgentPublisher
	SessionCopyForm subjectnames.SessionCopyForm
	// RoleSender sends what is for a role; nil leaves it to the listener. See Deps.RoleSender.
	RoleSender rolesend.Sender
}
