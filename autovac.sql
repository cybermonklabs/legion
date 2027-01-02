\pset tuples_only on
\pset format unaligned
\pset fieldsep ' | '
select 'AUTOVACUUM in', current_database(), 'now', clock_timestamp()::timestamptz(0), 'server start', pg_postmaster_start_time()::timestamptz(0), 'tables vacuumed or analyzed by it since that start', count(*) filter (where last_autovacuum > pg_postmaster_start_time() or last_autoanalyze > pg_postmaster_start_time()), 'its last work anywhere here', greatest(max(last_autovacuum), max(last_autoanalyze))::timestamptz(0) from pg_stat_all_tables;
select 'AUTOVACUUM of', schemaname || '.' || relname, 'vacuum', last_autovacuum::timestamptz(0), 'analyze', last_autoanalyze::timestamptz(0), pg_size_pretty(pg_table_size(relid)) from pg_stat_all_tables where last_autovacuum > pg_postmaster_start_time() or last_autoanalyze > pg_postmaster_start_time() order by greatest(last_autovacuum, last_autoanalyze) limit 12;
select 'WRITES by', backend_type, 'since', stats_reset::timestamptz(0), 'reads', sum(reads), 'writes', sum(writes) from pg_stat_io where backend_type in ('autovacuum worker', 'checkpointer', 'background writer') group by 2, 4 order by 2;
