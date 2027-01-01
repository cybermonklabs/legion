select 'DATABASES before:', string_agg(datname || ' ' || pg_size_pretty(pg_database_size(oid)), ', ' order by datname) from pg_database where datname like 'z_%';
drop database if exists z_own_before with (force);
checkpoint;
select 'DATABASES after:', string_agg(datname || ' ' || pg_size_pretty(pg_database_size(oid)), ', ' order by datname) from pg_database where datname like 'z_%';
select 'LOG', pg_size_pretty(sum(size)), 'of at most', current_setting('max_wal_size') from pg_ls_waldir();
