/* read only: is the repair of the windows owed, and what stands
beside the loaded copy */
select 'REPAIR', 'writers drained at', writers_drained_at, 'seed kind', seed_kind, 'completed at', completed_at from public.embedding_window_membership_repair;
select 'OWED', kind, count(*), count(reason) from public.embedding_window_membership_owed group by kind;
select 'STANDS', count(*) from public.schema_migrations;
select 'WAL', current_setting('wal_level'), current_setting('max_wal_senders');
select 'DATABASE', datname, pg_size_pretty(pg_database_size(oid)), datlocprovider, datcollate, coalesce(datcollversion, 'none') from pg_database order by pg_database_size(oid) desc;
select 'ENDS OF 17925', to_regclass('public.search_ends'), (select count(*) from information_schema.columns where table_schema = 'public' and column_name ~ 'ends_written');
