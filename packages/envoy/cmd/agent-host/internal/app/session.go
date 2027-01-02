package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
)

type sessionConfig struct {
	registration abi.Registration
	socketPath   string
	sink         abi.Sink
	store        abi.Store
}

type deliveryRunner interface {
	Run(context.Context) error
	Recent(limit int) []abi.Message
}

type sessionComponents struct {
	inbound   func(context.Context, abi.Registration) (abi.Inbound, error)
	registrar func(context.Context, abi.Inbound, abi.Sink) (abi.Registrar, error)
	delivery  func(context.Context, abi.Inbound, abi.Registrar, abi.Sink, abi.Store) (deliveryRunner, error)
	socket    func(context.Context, string, string, abi.Registrar, func(int) []abi.Message) error
	serve     func(context.Context, string) error
}

const sessionCloseBudget = 2 * time.Second

func runSession(ctx context.Context, config sessionConfig, components sessionComponents) (result error) {
	inbound, err := components.inbound(ctx, config.registration)
	if err != nil {
		return fmt.Errorf("open inbound: %w", err)
	}
	registrar, err := components.registrar(ctx, inbound, config.sink)
	if err != nil {
		return fmt.Errorf("open registrar: %w", err)
	}
	delivery, err := components.delivery(ctx, inbound, registrar, config.sink, config.store)
	if err != nil {
		return fmt.Errorf("open delivery: %w", err)
	}

	sessionCtx, cancelSession := context.WithCancelCause(ctx)
	inboundCtx, stopInbound := context.WithCancel(context.WithoutCancel(ctx))
	inboundDone := startWorker(inboundCtx, cancelSession, "inbound", inbound.Run)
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
	}()

	if _, err := registrar.Register(sessionCtx, config.registration); err != nil {
		return fmt.Errorf("register session: %w", err)
	}
	deliveryDone = startWorker(sessionCtx, cancelSession, "delivery", delivery.Run)
	if err := components.socket(sessionCtx, config.socketPath, config.registration.SessionID, registrar, delivery.Recent); err != nil {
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
