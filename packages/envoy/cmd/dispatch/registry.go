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

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deregisterTimeout = 5 * time.Second

// bootProbeTimeout bounds each probe that this process's boot makes of the database, below. It
// is the cold-read bound store.HealthProbe.SchemaVersionWithin exists to take, where
// store.HealthProbeTimeout - two seconds - is the warm one /healthz reads within, and it is fifteen
// times that.
//
// This probe is also the read that pays that cold dial. The health probe's pool
// (healthPurpose) opens on its first read (store.PurposePool.Open, MinConns 0), so
// whichever read comes first dials, and at boot that read is this one, under the thirty seconds
// below. Without the probe the cold read is the first /healthz a prober makes instead, which pays
// the dial inside those two seconds and answers 503 whenever the dial outlasts them, as a loaded
// database's can (dispatch://INFRA-985).
// TestTheBootProbeOutlastsTheWarmProbesBoundAndLeavesTheFirstHealthzWarm dials three seconds late,
// reads that first /healthz once, and requires 200 with db true.
//
// Thirty seconds fits under every deploy clock that acts on a slow boot. On GKE, where production
// runs, the one that waits for this process is its startup probe, and it is generous: ten seconds
// a period and a hundred and eighty failures, half an hour of /livez before the kubelet restarts
// the container (infra/gcp/dispatch_kube.go, answersProbe(8766, 10, 180), which dispatch_test.go
// holds at thirty minutes or more). The tight one is the compose deployment's:
// deploy/scripts/autodeploy.sh's wait_for_health gives a new image 90 s to answer /healthz and
// then rolls the image back. Thirty leaves the process time to exit 1 naming the cause before
// that 90 s, which is the failure an operator can read; two minutes - the floor pgxpool puts on a
// cold connect, which is what a read left unbounded would wait - is past it, so the rollback
// would have started before the process said anything. The compose healthcheck
// (deploy/compose/dispatch.compose.yml: start period 5 s, interval 10 s, three retries) is not a
// third clock: it marks the container unhealthy after about 35 s and nothing acts on that mark,
// since restart: unless-stopped restarts a container that exits, not one that is unhealthy. The
// bound is derived from the boot's own context, so a signal still ends the wait at once.
const bootProbeTimeout = 30 * time.Second

func joinRegistry(ctx context.Context, database *store.Store, health *store.HealthProbe, instance processes.Instance,
	assets []string, gate *readinessGate) (*processes.Registration, error) {
	precondition := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return readiness.CheckAssets(ctx, tx, instance.DashboardBuild, assets)
	}
	waitingForAssets, retryingConnection := false, false
	for first := true; ; first = false {
		var registration *processes.Registration
		var err error
		if first || retryingConnection {
			if _, err = health.SchemaVersionWithin(ctx, bootProbeTimeout); err != nil {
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
		return s.ConnectionException() || s.Is(pgerrcode.TooManyConnections, pgerrcode.AdminShutdown, pgerrcode.CrashShutdown, pgerrcode.CannotConnectNow)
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
