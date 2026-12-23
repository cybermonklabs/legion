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

// deregisterTimeout bounds the delete that takes this process out of the registry of live server
// processes at shutdown. It is one delete by primary key, so five seconds is a slow round trip
// rather than a slow statement; a deregistration that does not land leaves a row whose heartbeat
// has stopped, which drops out of the live window (processes.LiveWindow) on its own.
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

// joinRegistry enters this process into the registry of live server processes (INFRA-555) as
// instance once it holds its listener (bound, or inherited as DISPATCH_LISTEN_FD). It probes the
// database within bootProbeTimeout before trying to register. Admission checks the build's stored
// assets under the registry lock; when they are missing it waits for publication and tries again.
// In step-on mode a connection error, or a probe that reaches bootProbeTimeout, keeps the gate
// closed, and /readyz reports database beside registry until a readiness read succeeds. After two
// seconds, the process probes again and tries to register on a new connection.
// In step-off mode a connection error ends the boot without a retry.
// Until admission, step-off leaves requests queued on the listener and step-on serves only its
// starting handler; neither serves application requests.
// Registration refuses a key set a live peer does not share (processes.Register): a cookie this
// process minted would not verify there, or the reverse, and the people it signed in would be
// signed out on the next request the load balancer sends to the other. A refusal stands only once
// the refusing process has kept heartbeating for a live window and a heartbeat after it
// (Register's wait), so a process restarted after a kill starts once the dead process's row
// lapses. A refusal that stands ends the process with 1 before it serves application requests.
// The new pod stalls while the old ones keep serving. A signal during the wait ends it with 0.
// The registration's heartbeat runs until shutdown deregisters it, after the HTTP drain, so
// a draining process counts as live until its last request is answered. A heartbeat that lapsed
// (the process frozen, or cut from the database) or whose row was pruned checks the keys again
// before the process counts as live once more; beside a live process whose keys it does not share
// it refuses (Registration.Lost), and serving stops as at a signal and ends the process with 1
// once drained (serveUntilStopped). The caller starts the serving loops after admission.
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
			// Per-process heartbeat worker.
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
		// ctx is alive here, so a deadline is the probe's own bootProbeTimeout: a database that
		// drops packets rather than refusing them.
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

// isConnectionError recognizes a pgconn dial failure or closed connection, EOF or unexpected EOF,
// a network error (not the context deadline itself), or a Postgres connection exception (SQLSTATE
// class 08), too many connections (53300), admin shutdown (57P01), crash shutdown (57P02), or
// server not accepting connections (57P03). Each can clear without a change to the deployment: a
// 53300 slot frees once another client, such as a rolling release's old process, closes its
// connection. A server's SQLSTATE takes precedence over a connection wrapper, so every other code
// is permanent and needs a person, among them an invalid password (28P01), an invalid authorization
// (28000), a missing database (3D000), a missing privilege (42501) and the rest of class 53, such
// as out of memory (53200). Wrapped errors count too.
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

// schemaRefreshTimeout bounds one write of this process's schema numbers into its registry row
// (refreshRegistrySchema), so a database that does not answer delays the installer's next read by
// no more than this.
const schemaRefreshTimeout = 5 * time.Second

// refreshRegistrySchema writes the schema numbers this process serves now into its registry row
// (processes.Registration.RefreshSchema). The server runs it on every reinstall that moved the
// schema, before it closes its document sockets, and once after it registers, for a reinstall
// that came between the numbers its registration read and the moment the installer could reach
// the registration. A failure is logged: the row keeps its numbers until the next reinstall or
// the next refresh, and the document sockets are closed all the same.
func refreshRegistrySchema(ctx context.Context, registration *processes.Registration) {
	ctx, cancel := context.WithTimeout(ctx, schemaRefreshTimeout)
	defer cancel()
	if err := registration.RefreshSchema(ctx, func() (int, int) {
		return pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	}); err != nil {
		slog.Warn("dispatch: refresh this server process's schema numbers in the registry", "instance", registration.ID, "error", err)
	}
}

// deregisterAfterDrain is the deregistration shutdown runs once HTTP has drained: registration's
// row deleted within deregisterTimeout, a failure logged.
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
