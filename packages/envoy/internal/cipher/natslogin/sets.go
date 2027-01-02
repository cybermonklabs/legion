package natslogin

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natslayout"
)

// Sets are the auth services of this process, one for each set of servers: today's, and the new ones where
// config.NativeNATSURLsVariable names them. A request belongs to the set over whose connection it came.
// Today's alone decide whether the process is ready and whether it may take over from others, since it gives
// out every secret and answers every session: a fault of the new servers must not keep out a release of it.
// Once the new servers are the only ones, BROKER_NATS_URLS names them and they stand in the place of today's: with no
// second list, each server's own layout says with each request which rules hold there.
type Sets struct {
	today, native atomic.Pointer[natscallout.Service]
	stood         atomic.Bool
}

// LoginReady is an error until today's servers have taken the auth service, or have been silent for too long
// to wait for.
func (s *Sets) LoginReady() error {
	service := s.today.Load()
	if service == nil {
		return natscallout.ErrLoginPending
	}
	return service.LoginReady()
}

// JudgeReady is nil while the judge sees each sign-in at today's servers, and else why it does not.
func (s *Sets) JudgeReady() error {
	service := s.today.Load()
	if service == nil {
		return natscallout.ErrJudgePending
	}
	return service.JudgeReady()
}

// Stands is whether the process stands in the login's queue now, at today's servers and at the new ones.
func (s *Sets) Stands() (today, native bool) {
	stands := func(service *natscallout.Service) bool { return service != nil && service.LoginState().Level >= 0 }
	return stands(s.today.Load()), stands(s.native.Load())
}

// Stood is whether the process has stood in the queue of today's servers since its start, also where they are away now.
func (s *Sets) Stood() bool {
	today, _ := s.Stands()
	return today || s.stood.Load()
}

// Holds is true while a process that has yet to make its policy generation current must not: until it
// is healthy, and while today's servers refuse a process that an earlier silence of theirs had let pass.
func (s *Sets) Holds() bool {
	return s.LoginReady() != nil || s.today.Load().LoginState().Refused
}

// Running are the services that have started.
func (s *Sets) Running() []*natscallout.Service {
	var services []*natscallout.Service
	for _, set := range []*atomic.Pointer[natscallout.Service]{&s.today, &s.native} {
		if service := set.Load(); service != nil {
			services = append(services, service)
		}
	}
	return services
}

// Close ends both at the same time, since one can take as long as the whole stop has for it.
func (s *Sets) Close() {
	var closing sync.WaitGroup
	for _, service := range s.Running() {
		closing.Go(service.Close)
	}
	closing.Wait()
}

// atNativeLayout is deps for a server that names the step native: sessions get in on native alone, and no program
// but the topology Job makes a store. The writer hold is that of today's servers alone.
func atNativeLayout(deps natscallout.Deps) natscallout.Deps {
	deps.Hold = nil
	deps.LetsIn, deps.NeedsLayout, deps.StreamsOperatorMade = []sessionpath.Path{sessionpath.Native}, true, true
	return deps
}

// OnNewServers is deps for the new servers, which have log lines and series of their own.
func OnNewServers(deps natscallout.Deps) natscallout.Deps {
	deps.Log, deps.Metrics, deps.Hub = deps.Log.With("hub", "native"), deps.Metrics.On("native"), "native"
	return atNativeLayout(deps)
}

func startFirst(ctx context.Context, login *Login, deps natscallout.Deps) (*natscallout.Service, error) {
	settings := calloutSettings(login.options)
	if login.options.NATS.NativeURLs != nil {
		return login.start(ctx, settings, deps)
	}
	return login.startDeciding(ctx, settings, deps, func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		if step, err := natslayout.StepFromTags(req.ServerTags); err == nil && step == natslayout.StepNative {
			deps = atNativeLayout(deps)
			deps.Stored = login.Paths.Standing(login.Paths.Store.Stored)
		}
		return natscallout.Decide(ctx, deps, services, req)
	})
}

func calloutSettings(options Options) natscallout.Settings {
	nats := options.NATS
	return natscallout.Settings{
		Name: options.Callout,
		URLs: nats.URLs, URLsSetting: "BROKER_NATS_URLS", SeedFile: nats.SeedFile, IssuerSeedFile: nats.IssuerSeedFile,
		XKeySeedFile: nats.XKeySeedFile, Services: nats.Services, Account: nats.Account, Protected: nats.Protected,
		WakeReaders: nats.WakeReaders,
	}
}

// Start starts login at today's servers, and at the new ones where its settings name them. It answers the error of
// today's first start. answering runs once, as soon as one of the two answers. failed gets an error that today's
// servers give later. A fault at the new servers is logged and ends nothing.
func (s *Sets) Start(ctx context.Context, login *Login, deps natscallout.Deps, answering func(), failed func(error)) error {
	nats := login.options.NATS
	answering = sync.OnceFunc(answering)
	service, err := startFirst(ctx, login, deps)
	if err != nil {
		return err
	}
	s.today.Store(service)
	if nats.NativeURLs != nil {
		go s.answerNewServers(ctx, login, OnNewServers(deps), answering)
	}
	go func() {
		level, err := service.Answering(ctx)
		if err != nil {
			if ctx.Err() == nil {
				failed(err)
			}
			return
		}
		s.stood.Store(true)
		login.logJoined(deps.Log, nats.URLs, level)
		answering()
	}()
	return nil
}

func (l *Login) logJoined(log *slog.Logger, servers []string, level int) {
	if l.judges {
		log.Info("the judge listens in the hub's second queue, and answers nobody", "servers", strings.Join(servers, ","))
		return
	}
	log.Info("broker: the NATS auth service is answering", "servers", strings.Join(servers, ","), "services", len(l.options.NATS.Services), "login_level", level)
}

// answerNewServers starts the auth service of the new servers and calls answering once it answers there. An error of
// it ends nothing else: today's set goes on, and the gauges of the new one say that it does not answer.
func (s *Sets) answerNewServers(ctx context.Context, login *Login, deps natscallout.Deps, answering func()) {
	nats := login.options.NATS
	settings := calloutSettings(login.options)
	settings.URLs, settings.URLsSetting = nats.NativeURLs, config.NativeNATSURLsVariable
	service, err := login.start(ctx, settings, deps)
	if err == nil {
		s.native.Store(service)
		var level int
		if level, err = service.Answering(ctx); err == nil {
			login.logJoined(deps.Log, nats.NativeURLs, level)
			answering()
			return
		}
	}
	switch {
	case ctx.Err() != nil:
	case login.judges:
		deps.Log.Error("the judge does not listen at the new servers, and sees no sign-in there; it goes on at today's servers", "error", err)
	default:
		deps.Log.Error("broker: the NATS auth service does not answer the new servers, and nobody gets in there; today's servers go on",
			slog.Any("error", err))
	}
}
