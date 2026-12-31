package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
)

// MaintenanceSweepInterval is how often one process deletes the Idempotency-Keys and spent DPoP
// proofs past their windows, and how often one process settles the deliveries a process that died
// left owed that nothing can send any more (RunDeliveryResume). Nothing here
// is in a request's latency budget: a key is read by a repeat long before it is swept, a proof
// record only refuses a replay until its window ends, and an owed delivery is one whose sender
// already died, so a minute of delay costs nothing a caller can see, and a minutes-scale interval
// keeps these statements off any tight loop in production.
const MaintenanceSweepInterval = time.Minute

const maintenanceLease = "suggestion-outcomes"

func RunMaintenanceSweep(ctx context.Context, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	runMaintenanceSweepOn(ctx, clock.Real(), pool, interval, leases)
}

func runMaintenanceSweepOn(ctx context.Context, c clock.Clock, pool *store.Pool, interval time.Duration, leases duty.Leases) {
	duty.RunLeasedOn(ctx, c, nil, leases, maintenanceLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := core.WithSweepCutoff(ctx, c, interval)
		defer stop()
		maintenancePass(pass, pool)
	})
}

func maintenancePass(ctx context.Context, pool *store.Pool) {
	search.InstallWriteCountsTriggers(ctx, pool)
	if err := core.SweepPassError(ctx, platform.SweepRequestKeys(ctx, pool)); err != nil {
		slog.Warn("dispatch: idempotency key sweep failed", "error", err)
	}
	if err := core.SweepPassError(ctx, sweepRequestInvocations(ctx, pool)); err != nil {
		slog.Warn("dispatch: invocation sweep failed", "error", err)
	}
	proofs := dpopreplay.NewDPoPProofs(pool)
	_, err := proofs.Sweep(ctx, func() bool { return core.SweepStopped(ctx) })
	if err := core.SweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: DPoP proof sweep failed", "error", err)
	}
	if !core.SweepStopped(ctx) {
		if err := core.SweepPassError(ctx, apiissues.SweepIssueContinuations(ctx, pool)); err != nil {
			slog.Warn("dispatch: issue continuation sweep failed", "error", err)
		}
	}
	if err := core.SweepPassError(ctx, apigoing.SweepGoingRequests(ctx, pool, nil)); err != nil {
		slog.Warn("dispatch: going request sweep failed", "error", err)
	}
	if err := core.SweepPassError(ctx, goingrun.Recover(ctx, pool)); err != nil {
		slog.Warn("dispatch: command-bar run recovery failed", "error", err)
	}
	if err := core.SweepPassError(ctx, goingrun.Sweep(ctx, pool)); err != nil {
		slog.Warn("dispatch: command-bar run retention sweep failed", "error", err)
	}
	if !core.SweepStopped(ctx) {
		count, err := store.RepairMeaningVectorOwners(ctx, pool, store.MeaningVectorOwnerRepairBatch)
		if err := core.SweepPassError(ctx, err); err != nil {
			if errors.Is(err, store.ErrMeaningVectorOwnerRepairStatisticsUnavailable) && store.ReadSQLState(err).PgError() == nil {
				slog.Warn("dispatch: meaning vector owner repair failed", "error", err)
			} else {
				slog.Error("dispatch: meaning vector owner repair failed", "error", err)
			}
		} else if count > 0 {
			slog.Info("dispatch: meaning vector owners repaired", "count", count)
		}
	}
	marked, err := store.MarkMeaningVectorRepeats(ctx, pool)
	if err := core.SweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: meaning vector repeat pass failed; a later pass resumes it", "error", err)
	} else if marked > 0 {
		slog.Info("dispatch: meaning vector repeats marked", "owners", marked)
	}
	deleted, _, err := store.SweepStaleMeaningVectorCopies(ctx, pool)
	if err := core.SweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: stale meaning vector copy sweep failed; a later pass resumes it", "error", err)
	} else if deleted > 0 {
		slog.Info("dispatch: stale meaning vector copies deleted", "count", deleted)
	}
	if err := core.SweepPassError(ctx, search.SweepSearchRecords(ctx, pool)); err != nil {
		slog.Warn("dispatch: search record sweep failed", "error", err)
	}
	_, _, err = store.SweepEmbeddingsWriteCounts(ctx, pool, store.EmbeddingsWriteCountsSweepLimit)
	if err := core.SweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: embeddings write counts sweep failed", "error", err)
	}
	deleteUnlistedRecipients(ctx, pool)
}

func deleteUnlistedRecipients(ctx context.Context, pool *store.Pool) {
	// A write's recipients answer reads the mark and the rows only when an Idempotency-Key replays
	// it. A key answers for IdempotencyKeyTTL from its row, which is made before its write, but for a
	// checked admission's (requestKeyExpired), whose answer then looks the recipients up.
	deleted, err := store.DeleteUnlistedRecipients(ctx, pool, time.Now().Add(-contracts.IdempotencyKeyTTL-time.Hour), func() bool { return core.SweepStopped(ctx) })
	if err := core.SweepPassError(ctx, err); err != nil {
		slog.Warn("dispatch: the deletion of the recipients' rows no answers read lists failed", "error", err)
	}
	if deleted > 0 {
		slog.Info("dispatch: deleted the recipients' rows no answers read lists", "rows", deleted)
	}
}
