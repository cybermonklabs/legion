package main

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/privateprojects"
)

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
	state.runner.startJob(jobPrivateProjects, func() {
		(&privateprojects.Writer{Bucket: bucket, DB: state.database.Pool, Wake: state.wakes.privateProjects}).Run(state.ctx)
	})
	return func() { closeNATSOnExit(clock.Real(), "private-projects", bucket.Close) }
}
