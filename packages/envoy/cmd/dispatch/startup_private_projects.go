package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const privateProjectsWait = 5 * time.Second

func (state *startupState) startPrivateProjects() (closeBucket func()) {
	if state.natsClient == nil {
		return func() {}
	}
	if state.boot.NATSCredential.StaticUser() {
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
		Bucket: bucket, DB: state.database.Pool, Events: state.broker, Admins: state.restoreAdmins,
		Wake: state.wakes.privateProjects, Compared: compared,
	}
	state.runner.startJob(jobPrivateProjects, func() {
		state.privateProjects.Run(state.ctx)
	})
	return func() { closeNATSOnExit(clock.Real(), natsExitClient{"private-projects", bucket.Close}) }
}

func (state *startupState) restoreAdmins(ctx context.Context, q store.Queryer) []string {
	admins, err := access.Admins(ctx, q, state.boot.RoleFront, state.boot.Admins, time.Now())
	if err != nil {
		if !errors.Is(err, access.ErrGroupSetStale) {
			slog.Warn("dispatch: the private-projects writer reads no administrator this pass", "error", err)
		}
		return nil
	}
	return admins
}

func (state *startupState) awaitPrivateListed(ctx context.Context, project string) (visibility string, err error) {
	if state.natsClient == nil {
		return model.ProjectPrivate, nil
	}
	return state.privateProjects.AwaitListed(ctx, project)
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
