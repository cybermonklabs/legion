package main

import (
	"cmp"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deregisterTimeout = 5 * time.Second

// bootProbeTimeout bounds each boot probe of a deployment's database.
const bootProbeTimeout = 30 * time.Second

// bootProbe is the bound on each boot probe of the database: a deployment's bootProbeTimeout,
// or the shorter DISPATCH_TEST_BOOT_PROBE_TIMEOUT of a test process.
func bootProbe(boot bootConfig) time.Duration {
	return cmp.Or(boot.BootProbeTimeout, bootProbeTimeout)
}

func joinRegistry(ctx context.Context, database *store.Store, instance processes.Instance,
	assets []string, gate *readinessGate, probe time.Duration) (*processes.Registration, error) {
	precondition := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return readiness.CheckAssets(ctx, tx, instance.DashboardBuild, assets)
	}
	waitingForAssets, retryingConnection := false, false
	for first := true; ; first = false {
		var registration *processes.Registration
		var err error
		if first || retryingConnection {
			if _, err = database.Pool.HealthyWithin(ctx, probe); err != nil {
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
		if err := clock.Real().Sleep(ctx, readinessPollPeriod); err != nil {
			return nil, err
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
