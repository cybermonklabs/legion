-- drop-fill-b.sql: takes out the database of the trials of the nearest texts, whose rows and results are saved
drop database if exists z_fill_b with (force);
select 'DATABASES', string_agg(datname || ' ' || pg_size_pretty(pg_database_size(oid)), ', ' order by datname) from pg_database where datname like 'z\_%';
