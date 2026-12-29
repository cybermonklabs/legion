package main

import (
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

const privateProjectsWait = 5 * time.Second

func (state *startupState) startPrivateProjects() {
	if state.natsClient == nil || !state.runner.allows(jobPrivateProjects) {
		return
	}
	if envoybus.ConnectsAsStaticUser(state.env.lookup) {
		slog.Info("dispatch: the private-projects bucket is not written: Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
		return
	}
	bucket, err := envoybus.ConnectPrivateProjects("dispatch-private-projects", state.envoyConfig.Envoy.NatsURLs, state.env.lookup)
	if err != nil {
		slog.Error("dispatch: connect the private-projects bucket's writer", "error", err)
		state.exitBoot()
	}
	compared := make(chan error, 1)
	state.privateProjectsCompared = compared
	writer := &privateprojects.Writer{
		Bucket: bucket, DB: state.database.Pool, Events: state.broker, Admins: state.boot.Admins,
		Wake: state.wakes.privateProjects, Compared: compared,
	}
	state.privateProjectsStopped = state.runner.startTrackedJob(jobPrivateProjects, func() { writer.Run(state.ctx) })
	exit := &privateProjectsExit{clk: clock.Real(), bucket: bucket}
	state.privateProjectsCaptured = exit.closeCaptured
	state.closePrivateProjects = exit.close
}

func (state *startupState) closeExitClients(closeNATS func()) {
	var closing sync.WaitGroup
	closing.Go(closeNATS)
	if state.closePrivateProjects != nil {
		closing.Go(state.closePrivateProjects)
	}
	closing.Wait()
}

type privateProjectsExit struct {
	once   sync.Once
	clk    clock.Clock
	bucket *envoybus.PrivateProjects
}

func (p *privateProjectsExit) close() {
	p.once.Do(func() { closeNATSOnExit(p.clk, "private-projects", p.bucket.Close) })
}

func (p *privateProjectsExit) closeCaptured() {
	p.once.Do(func() { closeCapturedOnExit(p.clk, "private-projects", p.bucket.CaptureClose) })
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
