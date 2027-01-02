package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// executorLease is the part of a log that keeps an executor's registration alive and tells it the
// tool stops its incarnation owes: the harness's database, or the harness itself over a pod's log
// link.
type executorLease interface {
	RenewExecutor(ctx context.Context, id string, incarnation uuid.UUID) error
	ExecutorStops(ctx context.Context, id string, incarnation uuid.UUID) ([]sessionlog.ExecutorStop, error)
	FinishExecutorStop(ctx context.Context, reporter sessionlog.ExecutorCredential, stop sessionlog.ExecutorStop) error
}

var (
	_ executorLease = (*sessionlog.PG)(nil)
	_ executorLease = (*tunnel.LogClient)(nil)
)

// registrationGone reports an answer that says the registration no longer exists: the database's
// own error, or the harness's refusal of the incarnation over a pod's link.
func registrationGone(err error) bool {
	var refusal *tunnel.Refusal
	return errors.Is(err, sessionlog.ErrNoExecutor) || errors.As(err, &refusal) && refusal.Code == tunnel.CodeIncarnation
}

type executorRegistration struct {
	url    string
	failed <-chan error
	stop   func()
}

// startExecutor brings an executor up in the order its registration needs. It listens first, so
// the registration can carry the address the driver will dial; prepares the executor, which takes
// its directories and reads its record directory's identity, its host and the evidence it can
// actually produce; registers exactly what that reports; and only then starts the executor under
// the credential the log gave back. Nothing in the registration is the CLI's own guess.
func startExecutor(ctx context.Context, log *sessionlog.PG, cfg executor.Config, addr, url string, logger *slog.Logger) (*executor.Executor, executorRegistration, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, executorRegistration{}, err
	}
	if url == "" {
		url = "http://" + ln.Addr().String()
	}
	cfg.URL = url
	prepared, err := executor.PrepareRegistration(ctx, cfg)
	if err != nil {
		_ = ln.Close()
		return nil, executorRegistration{}, err
	}
	fail := func(err error) (*executor.Executor, executorRegistration, error) {
		_ = ln.Close()
		return nil, executorRegistration{}, errors.Join(err, prepared.Close())
	}
	incarnation, err := log.RegisterExecutor(ctx, prepared.Registration())
	if err != nil {
		return fail(err)
	}
	credential := sessionlog.ExecutorCredential{ExecutorID: cfg.ID, Incarnation: incarnation, Token: cfg.Token}
	ex, err := prepared.New(credential)
	if err != nil {
		return fail(err)
	}
	registration, err := serveExecutor(ctx, log, ex, ln, url, credential, logger)
	if err != nil {
		ex.Close()
		return nil, executorRegistration{}, err
	}
	return ex, registration, nil
}

func serveExecutor(ctx context.Context, log executorLease, ex *executor.Executor, ln net.Listener, url string, credential sessionlog.ExecutorCredential, logger *slog.Logger) (executorRegistration, error) {
	id, incarnation, token := credential.ExecutorID, credential.Incarnation, credential.Token
	handler, err := command.Handler(ex, token)
	if err != nil {
		_ = ln.Close()
		return executorRegistration{}, err
	}
	logger.Info("legion-harness executor: serving", "id", id, "url", url, "incarnation", incarnation)
	var unused unusedConns
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ConnState: unused.track}
	failed := make(chan error, 2)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve executor %s: %w", id, err)
		}
	}()
	lifetime, finish := context.WithCancel(ctx)
	kept := keepRegistration(lifetime, log, ex, credential, failed, logger)
	return executorRegistration{url: url, failed: failed, stop: func() {
		finish()
		if ex.Err() != nil {
			unused.close()
		}
		<-kept
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(bound); err != nil {
			_ = srv.Close()
		}
	}}, nil
}

// keepRegistration renews the registration every sixth of a lease and ends each tool call its
// incarnation owes a stop for, until ctx ends; the returned channel closes when both loops have
// returned. It sends failed the registration's loss once.
func keepRegistration(ctx context.Context, log executorLease, ex command.Commander, credential sessionlog.ExecutorCredential, failed chan<- error, logger *slog.Logger) <-chan struct{} {
	id, incarnation := credential.ExecutorID, credential.Incarnation
	var loops sync.WaitGroup
	loops.Go(func() {
		const interval = sessionlog.ExecutorLease / 6
		tick := time.NewTicker(interval)
		defer tick.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				start := time.Now()
				attempt, cancel := context.WithTimeout(ctx, interval)
				err := log.RenewExecutor(attempt, id, incarnation)
				cancel()
				if err == nil {
					last = start
				} else if registrationGone(err) || time.Since(last) >= sessionlog.ExecutorLease-interval {
					failed <- fmt.Errorf("executor %s lost its registration: %w", id, err)
					return
				} else if ctx.Err() == nil {
					logger.Warn("executor registration renewal failed; retrying", "id", id, "error", err)
				}
			}
		}
	})
	loops.Go(func() {
		tick := time.NewTicker(sessionlog.ExecutorLease / 6)
		defer tick.Stop()
		for ctx.Err() == nil {
			stopExecutorCalls(ctx, log, ex, credential, logger)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	done := make(chan struct{})
	go func() {
		loops.Wait()
		close(done)
	}()
	return done
}

// stopExecutorCalls ends each call this incarnation still owes a stop for, and acknowledges it
// with the registration credential the log now authenticates every report by.
func stopExecutorCalls(ctx context.Context, log executorLease, client command.Commander, credential sessionlog.ExecutorCredential, logger *slog.Logger) {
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
		err := client.Kill(attempt, command.Kill{Session: stop.Session, Call: stop.Call, Epoch: stop.Epoch})
		if err == nil {
			err = log.FinishExecutorStop(attempt, credential, stop)
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("executor still owes a tool stop", "id", id, "session", stop.Session, "call", stop.Call, "error", err)
		}
	}
}

type unusedConns struct {
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

func (u *unusedConns) track(conn net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case state != http.StateNew:
		delete(u.conns, conn)
	case u.closed:
		_ = conn.Close()
	default:
		if u.conns == nil {
			u.conns = make(map[net.Conn]struct{})
		}
		u.conns[conn] = struct{}{}
	}
}

func (u *unusedConns) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	for conn := range u.conns {
		_ = conn.Close()
	}
}
