package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deregisterTimeout bounds the delete that takes this process out of the registry of live server
// processes at shutdown. It is one delete by primary key, so five seconds is a slow round trip
// rather than a slow statement; a deregistration that does not land leaves a row whose heartbeat
// has stopped, which drops out of the live window (processes.LiveWindow) on its own.
const deregisterTimeout = 5 * time.Second

// bootProbeTimeout bounds the one probe that this process's boot makes of the database, below. It
// is the cold-read bound store.Pool.HealthyWithin exists to take, where
// store.HealthProbeTimeout - two seconds - is the warm one /healthz reads within, and it is fifteen
// times that.
//
// This probe is also the read that pays that cold dial. The health probe's pool opens on its
// first read (store.Pool.healthPool, MinConns 0), so whichever read comes first dials, and at
// boot that read is this one, under the thirty seconds below. Without the probe the cold read is
// the first /healthz a prober makes instead, which pays the dial inside those two seconds and
// answers 503 whenever the dial outlasts them, as a loaded database's can (dispatch://INFRA-985).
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
// instance, once it holds its listener (bound, or inherited as DISPATCH_LISTEN_FD) and before it
// serves its first request, after one probe the database answers within bootProbeTimeout, and
// starts the loops that run once it is registered. The kernel queues the connections that arrive
// meanwhile on the listener, and none is served until the registration admits this process. The
// registration refuses a key set a live peer does not share (processes.Register): a cookie this
// process minted would not verify there, or the reverse, and the people it signed in would be
// signed out on the next request the load balancer sends to the other. A refusal stands only once
// the refusing process has kept heartbeating for a live window and a heartbeat after it
// (Register's wait), so a process restarted after a kill starts once the dead process's row
// lapses; a refusal that stands ends the process with 1 in main, before anything is served, so a
// roll stalls on the new pod while the old ones keep serving, and a signal during the wait ends it
// with 0, logged at INFO, since a process stopped before it served anything has not failed. The
// registration's heartbeat runs until shutdown deregisters it, after the HTTP drain (shutdown), so
// a draining process counts as live until its last request is answered. A heartbeat that lapsed
// (the process frozen, or cut from the database) or whose row was pruned checks the keys again
// before the process counts as live once more; beside a live process whose keys it does not share
// it refuses (Registration.Lost), and serving stops as at a signal and ends the process with 1
// once drained (serveUntilStopped). The prune loop deletes what processes that died without
// deregistering left behind, once overall under its lease, on leases, the lease pool's connection
// reserved for it. Where the process has NATS, backfill, the CI head backfill startDelivery built,
// runs on the same goroutine and connection (delivery.CIHeadBackfill.Run): each tick runs the
// prune's pass under its lease (processes.PrunePass, processes.PruneLease), then the backfill's
// pass under its own where one is due, one after the other, so the pool holds no connection for the
// backfill and the two never hold two at once, and each keeps its own period; backfill is nil
// without NATS, which its asks go through, and the prune runs alone (processes.RunPrune). The
// announcer starts only now, so its first pass counts this process among the live ones and never
// announces a build the fleet is rolling away from.
func joinRegistry(ctx context.Context, database *store.Store, instance processes.Instance, leases duty.Leases,
	backfill *delivery.CIHeadBackfill, announcer *startup.Announcer) (*processes.Registration, error) {
	if _, err := database.Pool.HealthyWithin(ctx, bootProbeTimeout); err != nil {
		return nil, fmt.Errorf("probe the database: %w", err)
	}
	registration, err := processes.Register(ctx, database.Pool, instance)
	if err != nil {
		return nil, err
	}
	slog.Info("dispatch: registered this server process", "instance", registration.ID)
	if backfill != nil {
		go backfill.Run(ctx, leases, delivery.LeasedPass{
			Lease:    processes.PruneLease,
			Interval: processes.PruneInterval,
			Pass:     func(ctx context.Context) { processes.PrunePass(ctx, database.Pool) },
		})
	} else {
		go processes.RunPrune(ctx, database.Pool, leases)
	}
	go announcer.Run(ctx)
	return registration, nil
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
