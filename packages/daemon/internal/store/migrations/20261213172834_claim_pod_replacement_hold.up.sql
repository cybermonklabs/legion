-- 20261213172834_claim_pod_replacement_hold.up.sql — retain a task until actual displacement.
--
-- A replacement first records its operation, the old process incarnation and the old pod on
-- every affected claim. Shutdown can report a turn's end before the process is observed gone;
-- these preparations keep that end from retiring the interrupted task, including after restart
-- or deletion of the replacement's notice record. Ordinary same-process claim writes preserve
-- them. Only an acknowledged release after the actual act reads not-made, or a committed
-- departure from that process, clears them. No earlier row proves a preparation, so all three
-- columns start empty. This adds no run row, backfill, outbox kind or public wire field.
--
-- Before rollback, resolve every preparation while all daemons still understand these fields. An
-- older daemon does not honor them, even if the columns remain in the database. If an actual act
-- cannot be resolved, retain this schema and the newer daemon and report the unresolved state; do
-- not clear the preparation to permit downgrade. Once the read is empty, stop every daemon on the
-- database and run this way back before older ones. It drops only this migration's constraint and
-- three columns, then its version row. The guard refuses unresolved preparations even with the
-- daemons stopped. A repeated way back is safe.
--
-- The runbook is docs/kubernetes/the-ways-back-a-rollback-runs.md. Steps 1 to 3 below run before
-- the runbook's step 2 stops the daemons, with this release still running. Step 4 stops them and
-- reads again with every daemon stopped, before the runbook's step 5 runs this way back. Step 5 is
-- the runbook's step 7. This migration asks for nothing in the runbook's step 6.
-- 1. Before the runbook's step 2 stops the daemons, keep the current daemon and worker image
--    running for every project on the database. Read the unresolved preparations with
--    PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1:
--      select project, token, pod_replacement_operation,
--             pod_replacement_incarnation, pod_replacement_pod_uid
--      from claims
--      where pod_replacement_operation <> ''
--      order by project, token;
-- 2. Let the current daemon resolve each row from the runtime's actual state. If the replacement
--    did not happen, its sweep durably releases the preparation before allowing the task to retire
--    or be sent. If the suspension happened, the daemon keeps the preparation until it observes the
--    old process's displacement and durably takes its task back for the resumed session. A
--    successful replacement may already have deleted its operation/notice record; the claim's
--    preparation must still resolve. A runtime read or write that fails, has an uncertain outcome,
--    or cannot acquire the pod's launch turn does not authorize clearing the row.
-- 3. Repeat the read until it is empty. If a preparation cannot be resolved safely, retain the
--    schema and the current daemon and image, and report the unresolved project, claim, operation,
--    incarnation and pod. Do not clear it by hand, invent a process end or worker answer, or switch
--    to an older daemon to proceed.
-- 4. Once the read is empty, stop every daemon on the database, then, with every daemon stopped,
--    repeat the read before running any rollback SQL. If a row appeared before the stop, restart
--    the current daemon and return to step 2. Only an empty read permits the migration's way back.
--    Follow docs/kubernetes/the-ways-back-a-rollback-runs.md, including its reverse application
--    order and the other migrations' prerequisites. The way back refuses unresolved preparations
--    and drops only this migration's constraint and three columns, then its version row. It changes
--    no pending delivery, completed phase, session or stored run.
-- 5. Only after all required ways back finish may the daemon and worker image move to the target
--    release. Rolling forward adds the three fields empty; it does not restore a resolved
--    preparation.
--
-- begin;
-- do $wayback$ begin if exists (select 1 from information_schema.columns where table_schema=current_schema() and table_name='claims' and column_name='pod_replacement_operation') then if exists (select 1 from claims where pod_replacement_operation <> '') then raise exception 'resolve pod replacement preparations with the hold-aware daemon before rollback'; end if; end if; end $wayback$;
-- alter table claims drop constraint if exists claims_pod_replacement_hold_check, drop column if exists pod_replacement_operation, drop column if exists pod_replacement_incarnation, drop column if exists pod_replacement_pod_uid;
-- delete from schema_version where version=20261213172834;
-- commit;
alter table claims
	add column pod_replacement_operation text not null default '',
	add column pod_replacement_incarnation text not null default '',
	add column pod_replacement_pod_uid text not null default '',
	add constraint claims_pod_replacement_hold_check check (
		(pod_replacement_operation='' and pod_replacement_incarnation='' and pod_replacement_pod_uid='')
		or (pod_replacement_operation<>'' and pod_replacement_incarnation<>'' and pod_replacement_pod_uid<>'')
	);
