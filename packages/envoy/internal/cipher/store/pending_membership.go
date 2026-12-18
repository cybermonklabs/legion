package store

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// pendingMembershipBatchRows is the spec's bound of 1,000 rows per backfill batch.
const pendingMembershipBatchRows = 1000

// PendingMembershipGeneration is the membership generation this build's pending
// reads use: pending_membership_version() as this build's migrations define it.
// A migration that changes the derivation raises both, and adds its generation
// beside this one, so a pod of this build keeps reading this generation's ready
// marker, never the newest, while the later generation initializes.
const PendingMembershipGeneration int64 = 2

// pendingMembershipReconcileBatchRows sizes reconciliation's read-only pages.
// Reconciliation runs in one read-only REPEATABLE READ snapshot and takes no
// write locks, so the write batches' bound does not apply to it.
const pendingMembershipReconcileBatchRows = 25000

// PendingMembershipReport is the explicit runner's payload-free readback. Counts
// describe committed work, except reconciliation, which describes this run's
// single snapshot. An absent marker leaves Generation zero and writes no lines.
type PendingMembershipReport struct {
	Generation           int64
	SeedTriggerInstalled bool
	SeedCursor           string
	SeededRows           int64
	SeedComplete         bool
	TrackingActive       bool
	BackfilledRows       int64
	UncomputedRows       int64
	Reconciled           bool
	ReconciledAnchors    int64
	ReconciledRecords    int64
	Ready                bool
	FailingStage         string
}

// Write prints only initialization metadata, never source values or payloads.
func (r PendingMembershipReport) Write(w io.Writer) {
	if r.Generation == 0 {
		return
	}
	fmt.Fprintf(w, "migrate: pending membership generation=%d\n", r.Generation)
	fmt.Fprintf(w, "migrate: pending membership seed installed=%t rows=%d complete=%t\n", r.SeedTriggerInstalled, r.SeededRows, r.SeedComplete)
	fmt.Fprintf(w, "migrate: pending membership tracking active=%t\n", r.TrackingActive)
	if r.UncomputedRows < 0 {
		fmt.Fprintf(w, "migrate: pending membership backfill rows=%d uncomputed=unknown\n", r.BackfilledRows)
	} else {
		fmt.Fprintf(w, "migrate: pending membership backfill rows=%d uncomputed=%d\n", r.BackfilledRows, r.UncomputedRows)
	}
	fmt.Fprintf(w, "migrate: pending membership reconciliation passed=%t anchors=%d records=%d\n", r.Reconciled, r.ReconciledAnchors, r.ReconciledRecords)
	fmt.Fprintf(w, "migrate: pending membership completion ready=%t\n", r.Ready)
	stage := r.FailingStage
	if stage == "" {
		stage = "none"
	}
	fmt.Fprintf(w, "migrate: pending membership failing_stage=%s\n", stage)
}

const pendingMembershipReadback = `select generation,seed_trigger_installed,seed_cursor,seeded_rows,seed_complete,
 tracking_active,backfilled_rows,(select count(*) from pending_memberships where not computed),
 reconciled,reconciled_anchors,reconciled_records,ready,failing_stage
 from pending_membership_generations where generation=pending_membership_version()`

func readPendingMembership(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn) (r PendingMembershipReport, err error) {
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := run.Pin(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pendingMembershipReadback).Scan(&r.Generation, &r.SeedTriggerInstalled, &r.SeedCursor, &r.SeededRows, &r.SeedComplete,
			&r.TrackingActive, &r.BackfilledRows, &r.UncomputedRows, &r.Reconciled, &r.ReconciledAnchors, &r.ReconciledRecords, &r.Ready, &r.FailingStage)
	})
	return r, err
}

// initializePendingMembership runs only on migrateAll's already-owned runner
// connection and session lock. Boot never calls it, nor does it borrow a pool slot.
func initializePendingMembership(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn) (report PendingMembershipReport, resultErr error) {
	var present bool
	if err := conn.QueryRow(ctx, `select to_regclass('pending_membership_generations') is not null`).Scan(&present); err != nil {
		return report, err
	}
	if !present {
		return report, nil
	}
	stage := "active_maintenance"
	defer func() {
		if resultErr != nil {
			// The failed batch has rolled back. Read committed work on the same
			// connection, with the same bounded cleanup allowance as runner
			// release. A cancelled transport can make that count unavailable.
			report.UncomputedRows = -1
			if !conn.IsClosed() && report.Generation != 0 {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
				committed, err := readPendingMembership(cleanup, run, conn)
				cancel()
				if err == nil {
					report.UncomputedRows = committed.UncomputedRows
				}
			}
			report.FailingStage = stage
			resultErr = fmt.Errorf("pending membership %s: %w", stage, errors.Join(resultErr, ctx.Err()))
		}
	}()
	var err error
	report, err = readPendingMembership(ctx, run, conn)
	generationMissing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !generationMissing {
		return report, err
	}
	// Installed source triggers may already write anchors. Install active maintenance only
	// after migrateAll has committed every pending file and grant, also before a ready
	// generation's fast path.
	err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
		var installed bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from pg_trigger
   where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry' and not tgisinternal
    and tgenabled in ('O','A'))`).Scan(&installed); err != nil {
			return err
		}
		if installed {
			return nil
		}
		if _, err := tx.Exec(ctx, `lock table pending_memberships in share row exclusive mode nowait`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pending_membership_install_entries()`)
		return err
	})
	if err != nil {
		return report, err
	}
	if report.Ready {
		return report, nil
	}
	stage = "seed"
	if generationMissing || !report.SeedTriggerInstalled {
		err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
			if generationMissing {
				// Full tracking stays installed during a new generation's bounded
				// re-seed. Inherit it so source writers keep maintaining anchors.
				if err := tx.QueryRow(ctx, `insert into pending_membership_generations(generation,seed_trigger_installed,tracking_active)
   select pending_membership_version(),coalesce(bool_or(seed_trigger_installed),false),coalesce(bool_or(tracking_active),false)
   from pending_membership_generations returning generation,seed_trigger_installed`).Scan(&report.Generation, &report.SeedTriggerInstalled); err != nil {
					return err
				}
			}
			if report.SeedTriggerInstalled {
				return nil
			}
			// The first commit includes the install. Write metadata before taking
			// the source-table lock, and roll it all back if NOWAIT refuses.
			if _, err := tx.Exec(ctx, `update pending_membership_generations set failing_stage='seed',seed_trigger_installed=true where generation=$1`, report.Generation); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `lock table credential_requests in share row exclusive mode nowait`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select pending_membership_install_seed()`)
			return err
		})
		if err != nil {
			return report, err
		}
		report, err = readPendingMembership(ctx, run, conn)
		if err != nil {
			return report, err
		}
	}
	// Reconciliation is never resumed from a previous run's read snapshot.
	if err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pending_membership_generations set reconciled=false,reconciled_anchors=0,reconciled_records=0 where generation=$1`, report.Generation)
		return err
	}); err != nil {
		return report, err
	}
	report.Reconciled = false
	report.ReconciledAnchors = 0
	report.ReconciledRecords = 0
	beginStage := func(next string) error {
		stage = next
		report.FailingStage = next
		return pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update pending_membership_generations set failing_stage=$2 where generation=$1`, report.Generation, next)
			return err
		})
	}
	if err = beginStage("seed"); err != nil {
		return report, err
	}
	for !report.SeedComplete {
		var cursor string
		var count int64
		err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
			// The cursor and its data share this commit. A later derivation generation
			// invalidates old computed flags in these same bounded seed batches.
			rows, err := tx.Query(ctx, `select id from credential_requests where id>$1 order by id limit $2`, report.SeedCursor, pendingMembershipBatchRows)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			count = int64(len(ids))
			cursor = report.SeedCursor
			if len(ids) > 0 {
				cursor = ids[len(ids)-1]
				if _, err = tx.Exec(ctx, `insert into pending_memberships(record_id,approver,created_at)
     select id,approver,created_at from credential_requests where id=any($1::text[]) order by id
     on conflict(record_id) do update set computed=false where pending_memberships.computed`, ids); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `update pending_membership_generations set seed_cursor=$2,seeded_rows=seeded_rows+$3,seed_complete=$4 where generation=$1`, report.Generation, cursor, count, count == 0)
			return err
		})
		if err != nil {
			return report, err
		}
		report.SeedCursor = cursor
		report.SeededRows += count
		report.SeedComplete = count == 0
	}
	if err = beginStage("cutover"); err != nil {
		return report, err
	}
	if !report.TrackingActive {
		err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
			// NOWAIT releases the entire attempted set on rollback. No historical scan
			// or seed runs while this short source-table lock set is held.
			if _, err := tx.Exec(ctx, `lock table credential_requests,requests,credential_request_events,credential_request_dismissals in share row exclusive mode nowait`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select pending_membership_install_tracking()`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update pending_membership_generations set tracking_active=true where generation=$1`, report.Generation)
			return err
		})
		if err != nil {
			return report, err
		}
		report.TrackingActive = true
	}
	if err = beginStage("backfill"); err != nil {
		return report, err
	}
	for {
		var count int64
		err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select record_id from pending_memberships where not computed order by record_id limit $1 for update skip locked`, pendingMembershipBatchRows)
			if err != nil {
				return err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			count = int64(len(ids))
			if count == 0 {
				return tx.QueryRow(ctx, `select count(*) from pending_memberships where not computed`).Scan(&report.UncomputedRows)
			}
			// The locks above and this source recomputation are separate statements.
			if _, err = tx.Exec(ctx, `update pending_memberships a set stored_pending=d.stored_pending,pending=d.pending,expired=d.expired,
    dismissed=d.dismissed,computed=true,revision=a.revision+1 from pending_membership_derive($1::text[]) d where a.record_id=d.record_id`, ids); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `update pending_membership_generations set backfilled_rows=backfilled_rows+$2 where generation=$1`, report.Generation, count)
			return err
		})
		if err != nil {
			return report, err
		}
		report.BackfilledRows += count
		if count == 0 {
			if report.UncomputedRows != 0 {
				return report, fmt.Errorf("%d uncomputed anchors remain locked; retry the explicit migrate command", report.UncomputedRows)
			}
			break
		}
	}
	if err = beginStage("reconciliation"); err != nil {
		return report, err
	}
	err = reconcilePendingMembership(ctx, run, conn, &report)
	if err != nil {
		return report, err
	}
	if err = beginStage("index_validity"); err != nil {
		return report, err
	}
	err = pendingMembershipTx(ctx, run, conn, stage, func(tx pgx.Tx) error {
		var valid bool
		if err := tx.QueryRow(ctx, `with anchors as (
   select count(*)=6 and coalesce(bool_and(i.indisvalid and i.indisready),false) as valid
   from unnest(array['pending_memberships_pkey','pending_memberships_stored_pending','pending_memberships_pending',
    'pending_memberships_expired_stored','pending_memberships_expired_due','pending_memberships_uncomputed']) names(name)
   join pg_index i on i.indexrelid=to_regclass(names.name) and i.indrelid='pending_memberships'::regclass
  ), definitions(name,definition) as (values
   ('pending_membership_entries_pkey','CREATE UNIQUE INDEX pending_membership_entries_pkey ON %s USING btree (record_id)'),
   ('pending_membership_entries_stored_pending','CREATE INDEX pending_membership_entries_stored_pending ON %s USING btree (approver, created_at DESC, record_id DESC, stored_pending_from) WITH (deduplicate_items=off) WHERE (stored_pending IS NOT NULL)'),
   ('pending_membership_entries_pending','CREATE INDEX pending_membership_entries_pending ON %s USING btree (approver, created_at DESC, record_id DESC, pending_from, pending_until) WITH (deduplicate_items=off) WHERE (pending IS NOT NULL)'),
   ('pending_membership_entries_expired_stored','CREATE INDEX pending_membership_entries_expired_stored ON %s USING btree (approver, created_at DESC, record_id DESC) WHERE ((expired IS NOT NULL) AND lower_inf(expired))'),
   ('pending_membership_entries_expired_due','CREATE INDEX pending_membership_entries_expired_due ON %s USING btree (approver, lower(expired)) INCLUDE (created_at, record_id) WHERE ((expired IS NOT NULL) AND (NOT lower_inf(expired)))')
  ) select (select valid from anchors) and count(*)=5 and coalesce(bool_and(
   i.indisvalid and i.indisready and i.indrelid='pending_membership_entries'::regclass
   and pg_get_indexdef(i.indexrelid)=format(d.definition,format('%I.%I',n.nspname,t.relname))),false)
   from definitions d join pg_index i on i.indexrelid=to_regclass(d.name)
   join pg_class t on t.oid=i.indrelid join pg_namespace n on n.oid=t.relnamespace`).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errors.New("required membership indexes are missing, invalid, unready or have the wrong table or definition")
		}
		var uncomputed bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from pending_memberships where not computed)`).Scan(&uncomputed); err != nil {
			return err
		}
		if uncomputed {
			return errors.New("uncomputed anchors remain after reconciliation")
		}
		_, err := tx.Exec(ctx, `update pending_membership_generations set reconciled=true,reconciled_anchors=$2,reconciled_records=$3,
   ready=true,completed_at=now(),failing_stage='' where generation=$1`, report.Generation, report.ReconciledAnchors, report.ReconciledRecords)
		return err
	})
	if err != nil {
		return report, err
	}
	report.Ready = true
	report.FailingStage = ""
	return report, nil
}

// Every write transaction explicitly requests READ COMMITTED, even when the
// database default is stronger. Lock retries finish the transaction before the
// shared run's pause. NOWAIT's 55P03 enters that same existing retry policy.
func pendingMembershipTx(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, stage string, fn func(pgx.Tx) error) error {
	return run.RetryLockTimeouts(ctx, "pending membership "+stage, func(ctx context.Context) error {
		err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := run.Pin(ctx, tx); err != nil {
				return err
			}
			return fn(tx)
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			timeout := run.Timeout
			if timeout == 0 {
				timeout = pgmigrate.LockTimeout
			}
			return &pgmigrate.LockTimeoutError{Migration: "pending membership " + stage + " (NOWAIT or bounded lock)", Timeout: timeout, Err: err}
		}
		return err
	})
}

func reconcilePendingMembership(ctx context.Context, run pgmigrate.Locking, conn *pgx.Conn, report *PendingMembershipReport) error {
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := run.Pin(ctx, tx); err != nil {
			return err
		}
		cursor := ""
		for {
			var next string
			var count, mismatches, multipleRequests, multipleTerminal, activeMismatches int64
			err := tx.QueryRow(ctx, `with page as materialized (
    select * from pending_memberships where record_id>$1 order by record_id limit $2
   ), derived as materialized (select * from pending_membership_derive(array(select record_id from page)))
   select coalesce(max(a.record_id),''),count(*),
    count(*) filter(where not a.computed or (a.stored_pending,a.pending,a.expired,a.dismissed) is distinct from (d.stored_pending,d.pending,d.expired,d.dismissed)
     or cr.id is not null and (a.approver,a.created_at) is distinct from (cr.approver,cr.created_at)),
    count(*) filter(where d.request_count>1),count(*) filter(where d.terminal_event_count>1),
    count(*) filter(where
     (coalesce(not isempty(a.stored_pending),false) or coalesce(not isempty(a.pending),false) or coalesce(not isempty(a.expired),false))
     and (e.record_id is null or (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
      is distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired)))
   from page a join derived d using(record_id) left join credential_requests cr on cr.id=a.record_id
   left join pending_membership_entries e on e.record_id=a.record_id`, cursor, pendingMembershipReconcileBatchRows).Scan(&next, &count, &mismatches, &multipleRequests, &multipleTerminal, &activeMismatches)
			if err != nil {
				return err
			}
			report.ReconciledAnchors += count
			if mismatches != 0 || multipleRequests != 0 || multipleTerminal != 0 {
				return fmt.Errorf("anchor reconciliation found %d mismatches, %d source request multiplicities and %d machine-login terminal-event multiplicities",
					mismatches, multipleRequests, multipleTerminal)
			}
			if activeMismatches != 0 {
				return fmt.Errorf("active reconciliation found %d missing or stale entries", activeMismatches)
			}
			if count == 0 {
				break
			}
			cursor = next
		}
		cursor = ""
		for {
			var next string
			var count, missing int64
			err := tx.QueryRow(ctx, `with page as materialized (
    select id from credential_requests where id>$1 order by id limit $2
   ) select coalesce(max(p.id),''),count(*),count(*) filter(where a.record_id is null)
   from page p left join pending_memberships a on a.record_id=p.id`, cursor, pendingMembershipReconcileBatchRows).Scan(&next, &count, &missing)
			if err != nil {
				return err
			}
			report.ReconciledRecords += count
			if missing != 0 {
				return fmt.Errorf("source reconciliation found %d missing anchors", missing)
			}
			if count == 0 {
				break
			}
			cursor = next
		}
		cursor = ""
		for {
			var next string
			var count, mismatches int64
			err := tx.QueryRow(ctx, `with page as materialized (
    select * from pending_membership_entries where record_id>$1 order by record_id limit $2
   ) select coalesce(max(e.record_id),''),count(*),count(*) filter(where a.record_id is null
    or not (coalesce(not isempty(a.stored_pending),false) or coalesce(not isempty(a.pending),false) or coalesce(not isempty(a.expired),false))
    or (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
     is distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired))
   from page e left join pending_memberships a on a.record_id=e.record_id`, cursor, pendingMembershipReconcileBatchRows).Scan(&next, &count, &mismatches)
			if err != nil {
				return err
			}
			if mismatches != 0 {
				return fmt.Errorf("active reconciliation found %d extra or stale entries", mismatches)
			}
			if count == 0 {
				break
			}
			cursor = next
		}
		report.Reconciled = true
		return nil
	})
}
