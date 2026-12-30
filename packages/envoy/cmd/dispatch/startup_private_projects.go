package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
)

const privateProjectsWait = 5 * time.Second

func (state *startupState) openPrivateProjects() (closeBucket func()) {
	count := privateprojects.CountConfig{
		DB: state.database.Pool, Events: state.broker,
		Stores: slices.Compact(slices.Sorted(maps.Values(state.boot.PrivacyStores))),
	}
	if state.natsClient == nil {
		count.NoEnvoy = "Dispatch runs without NATS"
		state.privateSwitches = privateprojects.NewCount(count)
		state.refusePrivateSwitch("Dispatch runs without NATS, so it cannot write Envoy's list of private projects")
		return func() {}
	}
	if state.boot.NATSCredential.StaticUser() {
		count.NoEnvoy = "Dispatch connects as a static NATS user"
		state.privateSwitches = privateprojects.NewCount(count)
		state.refusePrivateSwitch("Dispatch connects as a static NATS user, which may not write Envoy's list of private projects")
		slog.Info("dispatch: the private-projects bucket is not written: Dispatch connects as a static NATS user, whose grant holds none of the bucket's calls")
		return func() {}
	}
	bucket, err := state.connectPrivateProjects()
	if err != nil {
		slog.Error("dispatch: connect the private-projects bucket's writer", "error", err)
		state.exitBoot()
	}
	if state.boot.PrivateSwitch {
		state.checkPrivateProjectsGrant(bucket)
	}
	count.Bucket, count.EventStore = bucket, privateprojects.NoEventStore
	if clickHouse := state.boot.ClickHouse; clickHouse.Enabled() {
		store, err := privateprojects.NewEventStore(clickHouse.URL, cmp.Or(clickHouse.Read, clickHouse.Schema))
		if err != nil {
			slog.Error("dispatch: read the event store's public projects", "error", err)
			state.exitBoot()
		}
		count.EventStore = store.Public
	}
	state.privateProjects = bucket
	state.privateSwitches = privateprojects.NewCount(count)
	return func() { closeNATSOnExit(clock.Real(), "private-projects", bucket.Close) }
}

func (state *startupState) refusePrivateSwitch(reason string) {
	if !state.boot.PrivateSwitch {
		return
	}
	slog.Error("dispatch: refusing the start", "error", privateSwitchSetting+" is on, but "+reason)
	state.exitBoot()
}

func (state *startupState) checkPrivateProjectsGrant(bucket *envoybus.PrivateProjects) {
	ctx, cancel := context.WithTimeout(state.ctx, privateProjectsWait)
	defer cancel()
	err := context.DeadlineExceeded
	if bucket.AwaitConnected(ctx) {
		err = bucket.MayWrite(ctx)
	}
	if errors.Is(err, envoybus.ErrRefused) {
		state.refusePrivateSwitch("Dispatch's NATS login may not write Envoy's list of private projects: " + err.Error())
	}
	if err != nil {
		slog.Warn("dispatch: starting without having checked that Dispatch may write Envoy's list of private projects",
			"setting", privateSwitchSetting, "error", err)
	}
}

func (state *startupState) startPrivateProjects() {
	if state.privateProjects == nil {
		state.runner.startJob(jobPrivateProjects, func() { state.privateSwitches.Run(state.ctx) })
		return
	}
	compared := make(chan error, 1)
	state.privateProjectsCompared = compared
	state.runner.startJob(jobPrivateProjects, func() {
		(&privateprojects.Writer{
			Bucket: state.privateProjects, DB: state.database.Pool, Events: state.broker, Admins: state.boot.Admins,
			Count: state.privateSwitches, Wake: state.wakes.privateProjects, Compared: compared,
		}).Run(state.ctx)
	})
}

func (state *startupState) connectPrivateProjects() (*envoybus.PrivateProjects, error) {
	return envoybus.ConnectPrivateProjects("dispatch-private-projects", state.envoyConfig.Envoy.NatsURLs, state.env.lookup, state.boot.NATSCredential, state.natsTries.After(state.natsClient))
}

func (state *startupState) awaitPrivateProjects() {
	if state.privateProjectsCompared == nil {
		return
	}
	wait := privateProjectsWait
	if bound := state.boot.NATSConnectTimeout; bound > 0 {
		wait = min(wait, bound)
	}
	started := time.Now()
	limit := time.NewTimer(wait)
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
