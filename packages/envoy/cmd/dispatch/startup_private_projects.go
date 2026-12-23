package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

// startPrivateProjects keeps Envoy's private-projects bucket holding the projects the database
// holds private, where NATS is configured and this process's roles run the writer (a `worker`
// job): a connection of its own (envoybus.PrivateProjects),
// which connects in the background as each NATS connection of the server does, so a bus that is
// down at boot holds nothing back. It answers the close of that connection, which closes nothing
// where NATS is off. A configuration the connection refuses is the one the publisher's connect
// already took (connectMessageBus), so its refusal here ends the boot as that one's would.
//
// A Dispatch that connects as a static NATS user (envoybus.ConnectsAsStaticUser) asks nothing, as a
// listener that connects as one does: only the auth service grants the bucket
// (natsgrant.PrivateProjectsWrite), and a hub rendered with private projects admits no static
// user, so the server would refuse every call and log each refusal.
func (state *startupState) startPrivateProjects() (closeBucket func()) {
	if state.natsClient == nil || !state.runner.allows(jobPrivateProjects) {
		return func() {}
	}
	if envoybus.ConnectsAsStaticUser(state.env.lookup) {
		slog.Info("dispatch: the private-projects bucket is not written: Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
		return func() {}
	}
	bucket, err := envoybus.ConnectPrivateProjects("dispatch-private-projects", state.envoyConfig.Envoy.NatsURLs, state.env.lookup)
	if err != nil {
		slog.Error("dispatch: connect the private-projects bucket's writer", "error", err)
		state.exitBoot()
	}
	// Timer that stays, also woken by each event commit (configureWakes).
	state.runner.startJob(jobPrivateProjects, func() {
		(&privateprojects.Writer{Bucket: bucket, DB: state.database.Pool, Wake: state.wakes.privateProjects}).Run(state.ctx)
	})
	return func() { closeNATSOnExit("private-projects", bucket.Close) }
}
