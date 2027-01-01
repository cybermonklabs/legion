package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

const privateProjectsWait = 5 * time.Second

func (state *startupState) startPrivateProjects() {
	if state.natsClient == nil || !state.runner.allows(jobPrivateProjects) {
		return
	}
	if state.boot.NATSCredential.StaticUser() {
		slog.Info("dispatch: the private-projects bucket is not written: Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
		return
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
	state.privateProjectsStopped = state.runner.startTrackedJob(jobPrivateProjects, func() { state.privateProjects.Run(state.ctx) })
	exit := &clientExit{clk: clock.Real(), name: "private-projects", client: bucket}
	state.privateProjectsCaptured = exit.closeCaptured
	state.closePrivateProjects = exit.close
}

func (state *startupState) closeExitClients(closeNATS func()) {
	closes := []func(){closeNATS, state.closeRooms}
	if state.closePrivateProjects != nil {
		closes = append(closes, state.closePrivateProjects)
	}
	closeTogether(closes...)
}

type clientExit struct {
	once   sync.Once
	clk    clock.Clock
	name   string
	client interface {
		Close()
		CaptureClose() (closeIt, release, joinTransport func())
	}
}

func (e *clientExit) close() {
	e.once.Do(func() { closeNATSOnExit(e.clk, natsExitClient{e.name, e.client.Close}) })
}

func (e *clientExit) closeCaptured() {
	e.once.Do(func() { closeCapturedOnExit(e.clk, e.name, e.client.CaptureClose) })
}

func (state *startupState) awaitPrivateListed(ctx context.Context, project string) (visibility string, err error) {
	if state.natsClient == nil {
		return model.ProjectPrivate, nil
	}
	return state.privateProjects.AwaitListed(ctx, project)
}

func (state *startupState) connectPrivateProjects() (*envoybus.PrivateProjects, error) {
	return envoybus.ConnectPrivateProjects("dispatch-private-projects", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, state.natsTries.After(state.natsClient))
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
