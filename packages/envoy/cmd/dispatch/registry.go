package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deregisterTimeout = 5 * time.Second

const bootProbeTimeout = 30 * time.Second

func joinRegistry(ctx context.Context, database *store.Store, instance processes.Instance,
	assets []string, gate *readinessGate) (*processes.Registration, error) {
	precondition := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		ready, err := readiness.CheckAssets(ctx, tx, instance.DashboardBuild, assets)
		if err != nil || !ready {
			return ready, err
		}
		// A live row of a build the CI repair fence does not count as metered closes the fence: this
		// build joins the metered builds in the transaction that admits the process, before its row
		// counts as live.
		return true, githubapp.AddRepairBuild(ctx, tx, instance.Commit)
	}
	waitingForAssets, retryingConnection := false, false
	for first := true; ; first = false {
		var registration *processes.Registration
		var err error
		if first || retryingConnection {
			if _, err = database.Pool.HealthyWithin(ctx, bootProbeTimeout); err != nil {
				err = fmt.Errorf("probe the database: %w", err)
			}
		}
		if err == nil {
			registration, err = processes.Register(ctx, database.Pool, instance, precondition)
		}
		switch {
		case err == nil:
			slog.Info("dispatch: registered this server process", "instance", registration.ID)
			return registration, nil
		case gate != nil && ctx.Err() != nil:
			return nil, err
		case errors.Is(err, processes.ErrNotYet):
			if gate != nil {
				gate.noteMissingAssets()
			}
			if !waitingForAssets {
				slog.Info("dispatch: waiting for this build's dashboard assets to register", "build", instance.DashboardBuild)
				waitingForAssets = true
			}
			retryingConnection = false
		case gate != nil && (isConnectionError(err) || errors.Is(err, context.DeadlineExceeded)):
			gate.noteFailedRead()
			if !retryingConnection {
				slog.Warn("dispatch: database connection failed during registration; retrying", "error", err)
			}
			retryingConnection = true
		default:
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(readinessPollPeriod):
		}
	}
}

func isConnectionError(err error) bool {
	if s := store.ReadSQLState(err); s.PgError() != nil {
		return s.ConnectionException() || s.Is(pgerrcode.TooManyConnections, pgerrcode.AdminShutdown, pgerrcode.CrashShutdown, pgerrcode.CannotConnectNow,
			pgerrcode.IdleInTransactionSessionTimeout)
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok {
		return true
	}
	if errors.Is(err, pgconn.ErrConnClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	networkErr, ok := errors.AsType[net.Error](err)
	return ok && networkErr != context.DeadlineExceeded
}

const schemaRefreshTimeout = 5 * time.Second

func refreshRegistrySchema(ctx context.Context, registration *processes.Registration) {
	ctx, cancel := context.WithTimeout(ctx, schemaRefreshTimeout)
	defer cancel()
	if err := registration.RefreshSchema(ctx, func() (int, int) {
		return pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	}); err != nil {
		slog.Warn("dispatch: refresh this server process's schema numbers in the registry", "instance", registration.ID, "error", err)
	}
}

func deregisterAfterDrain(registration *processes.Registration) func() {
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), deregisterTimeout)
		defer cancel()
		if err := registration.Deregister(ctx); err != nil {
			slog.Warn("dispatch: deregister this server process", "instance", registration.ID, "error", err)
			return
		}
		slog.Info("dispatch: deregistered this server process", "instance", registration.ID)
	}
}
