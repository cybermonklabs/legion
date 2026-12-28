package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/clikit"
)

var mainNotified = []syscall.Signal{syscall.SIGINT, syscall.SIGTERM}

func endedBySignal(cause error) (status int, ok bool) {
	if errors.Is(cause, errHangup) {
		return 128 + int(syscall.SIGHUP), true
	}
	for _, sig := range mainNotified {
		if clikit.EndedBy(cause, sig) {
			return 128 + int(sig), true
		}
	}
	return 0, false
}

var errHangup = errors.New(syscall.SIGHUP.String() + " signal received")

func hangupCancels(ctx context.Context) (context.Context, func()) {
	if signal.Ignored(syscall.SIGHUP) {
		return ctx, func() {}
	}
	hup, cancel := context.WithCancelCause(ctx)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP)
	done, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-signals:
			cancel(errHangup)
		case <-done:
		}
	}()
	return hup, sync.OnceFunc(func() {
		signal.Stop(signals)
		close(done)
		<-watched
		select {
		case <-signals:
			cancel(errHangup)
		default:
		}
		cancel(nil)
	})
}

func signalled(ctx context.Context) (int, bool) {
	if cause := context.Cause(ctx); cause != nil {
		return endedBySignal(cause)
	}
	return 0, false
}
