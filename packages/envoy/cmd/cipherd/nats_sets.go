package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natslayout"
)

// natsSets are the auth services of this process, one for each set of servers: today's, and the new ones where
// config.NativeNATSURLsVariable names them. A request belongs to the set over whose connection it came.
// Today's alone decide whether the process is ready and whether it may take over from others, since it gives
// out every secret and answers every session: a fault of the new servers must not keep out a release of it.
// Once the new servers are the only ones, BROKER_NATS_URLS names them and they stand in the place of today's: with no
// second list, each server's own layout says with each request which rules hold there.
type natsSets struct {
	today, native atomic.Pointer[natscallout.Service]
}

// loginReady is an error until today's servers have taken the auth service, or have been silent for too long
// to wait for.
func (s *natsSets) loginReady() error {
	service := s.today.Load()
	if service == nil {
		return natscallout.ErrLoginPending
	}
	err := service.LoginReady()
	if errors.Is(err, natscallout.ErrLoginRefused) {
		return api.ErrLoginRefused
	}
	return err
}

// holds is true while a process that has yet to make its policy generation current must not: until it
// is healthy, and while today's servers refuse a process that an earlier silence of theirs had let pass.
func (s *natsSets) holds() bool {
	return s.loginReady() != nil || s.today.Load().LoginState().Refused
}

func (s *natsSets) running() []*natscallout.Service {
	var services []*natscallout.Service
	for _, set := range []*atomic.Pointer[natscallout.Service]{&s.today, &s.native} {
		if service := set.Load(); service != nil {
			services = append(services, service)
		}
	}
	return services
}

// close ends both at the same time, since one can take as long as the whole stop has for it.
func (s *natsSets) close() {
	var closing sync.WaitGroup
	for _, service := range s.running() {
		closing.Go(service.Close)
	}
	closing.Wait()
}

// atNativeLayout is deps for a server that names the step native: sessions get in on native alone, and no program
// but the topology Job makes a store. The writer hold is that of today's servers alone.
func atNativeLayout(deps natscallout.Deps) natscallout.Deps {
	fault, hold, letsIn, streams := os.Getenv("ONESET_FAULT"), deps.Hold, deps.LetsIn, deps.StreamsOperatorMade
	deps.Hold = nil
	deps.LetsIn, deps.NeedsLayout, deps.StreamsOperatorMade = []sessionpath.Path{sessionpath.Native}, true, true
	switch fault {
	case "hold":
		deps.Hold = hold
	case "letsin":
		deps.LetsIn = letsIn
	case "streams":
		deps.StreamsOperatorMade = streams
	case "paths":
		deps.StoredPath = nil
	case "writes":
		deps.StoredPath = deps.Paths
	}
	return deps
}

// onNewServers is deps for the new servers beside today's, where a program that names no path signs in.
func onNewServers(deps natscallout.Deps) natscallout.Deps {
	deps.Log, deps.Metrics = deps.Log.With("hub", "native"), deps.Metrics.On("native")
	if os.Getenv("ONESET_FAULT") != "both" {
		deps.StoredPath = nil
	}
	return atNativeLayout(deps)
}

func startFirst(ctx context.Context, nats config.NATSCallout, deps natscallout.Deps) (*natscallout.Service, error) {
	if nats.NativeURLs != nil {
		return natscallout.Start(ctx, calloutSettings(nats), deps)
	}
	return natscallout.StartDeciding(ctx, calloutSettings(nats), deps, decideByLayout)
}

func decideByLayout(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
	if step, err := natslayout.StepFromTags(req.ServerTags); err == nil && step == natslayout.StepNative && os.Getenv("ONESET_FAULT") != "layout" {
		deps = atNativeLayout(deps)
	}
	return natscallout.Decide(ctx, deps, services, req)
}

func calloutSettings(nats config.NATSCallout) natscallout.Settings {
	return natscallout.Settings{
		URLs: nats.URLs, URLsSetting: "BROKER_NATS_URLS", SeedFile: nats.SeedFile, IssuerSeedFile: nats.IssuerSeedFile,
		XKeySeedFile: nats.XKeySeedFile, Services: nats.Services, Account: nats.Account, Protected: nats.Protected,
		WakeReaders: nats.WakeReaders,
	}
}

// answerNewServers starts the auth service of the new servers and calls answering once it answers there. An error of
// it ends nothing else: today's set goes on, and the gauges of the new one say that it does not answer.
func (s *natsSets) answerNewServers(ctx context.Context, nats config.NATSCallout, deps natscallout.Deps, answering func()) {
	settings := calloutSettings(nats)
	settings.URLs, settings.URLsSetting = nats.NativeURLs, config.NativeNATSURLsVariable
	service, err := natscallout.Start(ctx, settings, deps)
	if err == nil {
		s.native.Store(service)
		var level int
		if level, err = service.Answering(ctx); err == nil {
			deps.Log.Info("broker: the NATS auth service is answering", "servers", strings.Join(nats.NativeURLs, ","), "services", len(nats.Services), "login_level", level)
			answering()
			return
		}
	}
	if ctx.Err() == nil {
		deps.Log.Error("broker: the NATS auth service does not answer the new servers, and nobody gets in there; today's servers go on",
			slog.Any("error", err))
	}
}
