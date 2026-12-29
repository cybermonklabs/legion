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
-- Before rollback, resolve every preparation while all daemons still understand these fields,
-- as docs/rollbacks/20261213172834_claim_pod_replacement_hold.md requires. An older daemon does
-- not honor them. If an actual act cannot be resolved, retain this schema and the newer daemon
-- and report the unresolved state; do not clear the preparation to permit downgrade. Once the
-- read is empty, stop every daemon on the database and run this way back before older ones.
-- It drops only this migration's constraint and three columns, then its version row. The guard
-- refuses unresolved preparations even with the daemons stopped. A repeated way back is safe.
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
