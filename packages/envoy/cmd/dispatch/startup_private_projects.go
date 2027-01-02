package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

const privateProjectsWait = 5 * time.Second

func (state *startupState) startPrivateProjects() (closeBucket func()) {
	if state.natsClient == nil {
		return func() {}
	}
	if state.cannotListPrivateProjects() {
		slog.Info("dispatch: the private-projects bucket is not written: Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
		return func() {}
	}
	bucket, err := state.connectPrivateProjects()
	if err != nil {
		slog.Error("dispatch: connect the private-projects bucket's writer", "error", err)
		state.exitBoot()
	}
	compared := make(chan error, 1)
	state.privateProjectsCompared = compared
	state.privateProjects = &privateprojects.Writer{
		Bucket: bucket, DB: state.database.Pool, Events: state.broker, Admins: state.boot.Admins,
		Wake: state.wakes.privateProjects, Compared: compared,
	}
	state.runner.startJob(jobPrivateProjects, func() {
		state.privateProjects.Run(state.ctx)
	})
	return func() { closeNATSOnExit(clock.Real(), natsExitClient{"private-projects", bucket.Close}) }
}

func (state *startupState) cannotListPrivateProjects() bool {
	return state.natsClient != nil && state.boot.NATSCredential.StaticUser()
}

func (state *startupState) awaitPrivateListed(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error) {
	if state.natsClient == nil {
		return model.ProjectPrivate, 0, nil
	}
	return state.privateProjects.AwaitListed(ctx, project, until)
}

func (state *startupState) awaitPrivateHeld() func(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error) {
	if !state.boot.SwitchWaitsForSessionDatabases {
		return nil
	}
	return func(ctx context.Context, project string, until time.Time) (string, int64, error) {
		return privateprojects.AwaitHeld(ctx, state.database.Pool, project, until)
	}
}

func (state *startupState) connectPrivateProjects() (*envoybus.PrivateProjects, error) {
	return envoybus.ConnectPrivateProjects("dispatch-private-projects", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, state.natsLogger(), state.natsTries.After(state.natsClient))
}

func (state *startupState) awaitPrivateProjects() {
	if state.privateProjectsCompared == nil {
		return
	}
	started := time.Now()
	limit := time.NewTimer(privateProjectsWait)
	defer limit.Stop()
	reason := "no comparison ended in time"
	select {
	case err := <-state.privateProjectsCompared:
		if err == nil {
			slog.Info("dispatch: compared the list of private projects with the database before serving", "waited_ms", time.Since(started).Milliseconds())
			return
		}
		reason = err.Error()
	case <-limit.C:
	case <-state.ctx.Done():
		return
	}
	slog.Warn("dispatch: serving without having compared the list of private projects with the database",
		"reason", reason, "waited_ms", time.Since(started).Milliseconds())
}
