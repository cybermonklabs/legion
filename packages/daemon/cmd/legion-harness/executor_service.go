package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type executorRegistration struct {
	url    string
	failed <-chan error
	stop   func()
}

func serveExecutor(ctx context.Context, log *sessionlog.PG, ex *executor.Executor, id, addr, token, url string, logger *slog.Logger) (executorRegistration, error) {
	handler, err := executor.Handler(ex, token)
	if err != nil {
		return executorRegistration{}, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return executorRegistration{}, err
	}
	if url == "" {
		url = "http://" + ln.Addr().String()
	}
	incarnation, err := log.RegisterExecutor(ctx, sessionlog.Executor{ID: id, URL: url, Token: token})
	if err != nil {
		_ = ln.Close()
		return executorRegistration{}, err
	}
	ex.BindRegistration(incarnation)
	logger.Info("legion-harness executor: serving", "id", id, "url", url, "incarnation", incarnation)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 2)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve executor %s: %w", id, err)
		}
	}()
	lifetime, finish := context.WithCancel(ctx)
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		const interval = sessionlog.ExecutorLease / 6
		tick := time.NewTicker(interval)
		defer tick.Stop()
		last := time.Now()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
				start := time.Now()
				attempt, cancel := context.WithTimeout(lifetime, interval)
				err := log.RenewExecutor(attempt, id, incarnation)
				cancel()
				if err == nil {
					last = start
				} else if errors.Is(err, sessionlog.ErrNoExecutor) || time.Since(last) >= sessionlog.ExecutorLease-interval {
					failed <- fmt.Errorf("executor %s lost its registration: %w", id, err)
					return
				} else if lifetime.Err() == nil {
					logger.Warn("executor registration renewal failed; retrying", "id", id, "error", err)
				}
			}
		}
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		client := executor.NewClient("http://"+ln.Addr().String(), token, nil)
		tick := time.NewTicker(sessionlog.ExecutorLease / 6)
		defer tick.Stop()
		for lifetime.Err() == nil {
			stopExecutorCalls(lifetime, log, client, sessionlog.ExecutorCredential{ExecutorID: id, Incarnation: incarnation, Token: token}, logger)
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return executorRegistration{url: url, failed: failed, stop: func() {
		finish()
		<-renewed
		<-stopped
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(bound); err != nil {
			_ = srv.Close()
		}
	}}, nil
}

// stopExecutorCalls ends each call this incarnation still owes a stop for, and acknowledges it
// with the registration credential the log now authenticates every report by.
func stopExecutorCalls(ctx context.Context, log *sessionlog.PG, client executor.Commander, credential sessionlog.ExecutorCredential, logger *slog.Logger) {
	id, incarnation := credential.ExecutorID, credential.Incarnation
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	stops, err := log.ExecutorStops(lookup, id, incarnation)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("executor could not read its owed stops", "id", id, "error", err)
		}
		return
	}
	for _, stop := range stops {
		if ctx.Err() != nil {
			return
		}
		attempt, cancel := context.WithTimeout(ctx, driver.DefaultExecutorCallTimeout)
		err := client.Kill(attempt, executor.Kill{Session: stop.Session, Call: stop.Call, Epoch: stop.Epoch})
		if err == nil {
			err = log.FinishExecutorStop(attempt, credential, stop)
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("executor still owes a tool stop", "id", id, "session", stop.Session, "call", stop.Call, "error", err)
		}
	}
}
