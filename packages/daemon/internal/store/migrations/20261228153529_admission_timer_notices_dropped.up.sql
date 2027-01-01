-- 20261228153529_admission_timer_notices_dropped.up.sql — delete every queued notice of a kind this daemon no
-- longer has, and take the tick keys it no longer has off each queued tick: the outbox decodes strictly. The
-- admission timers are gone: the architect's design-gate reminder (notice kind design-gate-overdue), the
-- stalled-tree notice to the controller (controller_notice kind tree-stalled), and the tick's lists of silent
-- workers (silent) and stalled merges (stalledMerges). Each was a reminder, so nothing is owed in its place: the
-- pass a fact causes starts a missing agent, and a live agent asks for its own work.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends this header, its
-- last paragraph (migrations.WayBack). It deletes this migration's version row, so a roll forward runs this file
-- again. The rows this deleted and the lists it took off queued ticks do not come back. Each statement runs again
-- with no error.
--
-- A rollback that goes below the release that reminds architects of an overdue design gate owes
-- one more step, because that release writes the notices this file deletes. Earlier daemons cannot
-- decode a design-gate-overdue notice. One of these rows on retry backoff makes the earlier
-- daemon's GET /legion/v1/state fail for the whole project: the state read decodes every waiting
-- architect notice, not just the notices it displays. So with every daemon stopped, after the
-- runbook's step 2 and before its step 5 runs the ways back
-- (docs/kubernetes/the-ways-back-a-rollback-runs.md), with <PROJECT> the project key from
-- legion.yaml, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, run:
--   delete from outbox
--   where project = '<PROJECT>'
--     and kind = 'notice'
--     and payload->>'kind' = 'design-gate-overdue';
-- The outbox deletes finished rows. This statement discards only the reminders still queued for
-- that project; it leaves other notices and design-gate registrations intact. Keep the remaining
-- slow-before-gate marks in architect_stalled_notices. The daemon clears a mark when it drops the
-- last queued reminder because the root left admitted in the same run. This rollback does not
-- clear marks for the rows it deletes. The earlier daemon still shows the stall in state. It does
-- not send a controller notice for a marked run, even if the rollback discarded that run's
-- reminder.
--
-- begin;
-- delete from schema_version where version = 20261228153529;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');

update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');
