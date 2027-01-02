package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/transport"
)

type sessionConfig struct {
	registration abi.Registration
	socketPath   string
	sink         abi.Sink
	store        abi.Store
	transport    transport.Config
}

type deliveryRunner interface {
	Run(context.Context) error
	Recent(limit int) []abi.Message
}

type observedRegistrar struct {
	abi.Registrar
	status func() transport.Status
}

func (r observedRegistrar) Describe(ctx context.Context) (abi.SessionView, error) {
	view, err := r.Registrar.Describe(ctx)
	if err != nil {
		return abi.SessionView{}, err
	}
	status := r.status()
	view.Transport, view.Build, view.Connected = string(status.Transport), status.Build, status.Connected
	return view, nil
}

type selectedRegistrar struct {
	controller *transport.Controller
	listener   abi.Registrar
}

func (r selectedRegistrar) Register(ctx context.Context, registration abi.Registration) (abi.Answer, error) {
	return r.controller.Registrar(r.listener).Register(ctx, registration)
}

func (r selectedRegistrar) Follow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	return r.controller.Registrar(r.listener).Follow(ctx, topics)
}

func (r selectedRegistrar) Unfollow(ctx context.Context, topics []string) (abi.FollowAnswer, error) {
	return r.controller.Registrar(r.listener).Unfollow(ctx, topics)
}

func (r selectedRegistrar) Role(ctx context.Context, want string) (abi.RoleAnswer, error) {
	return r.controller.Registrar(r.listener).Role(ctx, want)
}

func (r selectedRegistrar) Describe(ctx context.Context) (abi.SessionView, error) {
	return r.controller.Registrar(r.listener).Describe(ctx)
}

func (r selectedRegistrar) End(ctx context.Context) error {
	return r.controller.Registrar(r.listener).End(ctx)
}

type sessionComponents struct {
	inbound   func(context.Context, transport.Config) (selectedInbound, error)
	registrar func(context.Context, abi.Inbound, abi.Sink) (abi.Registrar, error)
	delivery  func(context.Context, abi.Inbound, abi.Registrar, abi.Sink, abi.Store) (deliveryRunner, error)
	socket    func(context.Context, string, string, abi.Registrar, func(int) []abi.Message) error
	serve     func(context.Context, string) error
}

const sessionCloseBudget = 2 * time.Second

func runSession(ctx context.Context, config sessionConfig, components sessionComponents) (result error) {
	openInbound := components.inbound
	if openInbound == nil {
		openInbound = openSessionInbound
	}
	config.transport.Session = config.registration.SessionID
	config.transport.Registration = config.registration
	config.transport.Sink, config.transport.Store = config.sink, config.store
	inbound, err := openInbound(ctx, config.transport)
	if err != nil {
		return fmt.Errorf("open inbound: %w", err)
	}
	registrar, err := components.registrar(ctx, inbound.Inbound, config.sink)
	if err != nil {
		return fmt.Errorf("open registrar: %w", err)
	}
	if controller, ok := inbound.Inbound.(*transport.Controller); ok {
		registrar = selectedRegistrar{controller: controller, listener: registrar}
	}
	delivery, err := components.delivery(ctx, inbound.Inbound, registrar, config.sink, config.store)
	if err != nil {
		return fmt.Errorf("open delivery: %w", err)
	}

	sessionCtx, cancelSession := context.WithCancelCause(ctx)
	inboundCtx, stopInbound := context.WithCancel(context.WithoutCancel(ctx))
	inboundDone := startWorker(inboundCtx, cancelSession, "inbound", inbound.Run)
	var renewalDone <-chan struct{}
	if inbound.renew != nil {
		renewalDone = startWorker(inboundCtx, cancelSession, "renew inbound credential", inbound.renew)
	}
	var deliveryDone <-chan struct{}
	defer func() {
		cancelSession(nil)
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCloseBudget)
		defer cancel()
		if deliveryDone != nil {
			result = errors.Join(result, waitForWorker(cleanup, "delivery", deliveryDone), config.store.FlushState(cleanup), registrar.End(cleanup))
		}
		stopInbound()
		result = errors.Join(result, waitForWorker(cleanup, "inbound", inboundDone))
		if renewalDone != nil {
			result = errors.Join(result, waitForWorker(cleanup, "renew inbound credential", renewalDone))
		}
	}()

	if _, err := registrar.Register(sessionCtx, config.registration); err != nil {
		return fmt.Errorf("register session: %w", err)
	}
	deliveryDone = startWorker(sessionCtx, cancelSession, "delivery", delivery.Run)
	observed := observedRegistrar{Registrar: registrar, status: inbound.status}
	recent := delivery.Recent
	if controller, ok := inbound.Inbound.(*transport.Controller); ok {
		recent = func(limit int) []abi.Message { return controller.Recent(limit, delivery.Recent) }
	}
	if err := components.socket(sessionCtx, config.socketPath, config.registration.SessionID, observed, recent); err != nil {
		return fmt.Errorf("start local socket: %w", err)
	}
	if err := components.serve(sessionCtx, config.socketPath); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	if ctx.Err() == nil {
		return context.Cause(sessionCtx)
	}
	return nil
}

func startWorker(ctx context.Context, stop context.CancelCauseFunc, name string, run func(context.Context) error) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := run(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("stopped before the session ended")
		}
		stop(fmt.Errorf("%s: %w", name, err))
	}()
	return done
}

func waitForWorker(ctx context.Context, name string, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop %s: %w", name, ctx.Err())
	}
}
