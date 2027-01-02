/* reads only: the kit wants the list of the tables as they were built in its output folder, and a restored server does not have it.
beside the loaded copy */
\pset tuples_only on
\pset format unaligned
select 'OUT holds ' || count(*) || ' files of trials, the list is ' || case when bool_or(f = 'tables-Rt-built.txt') then 'there' else 'not there' end from pg_ls_dir('/work/out/times') f where f like 'try-%' or f = 'tables-Rt-built.txt';
\o /work/out/times/tables-Rt-built.txt
select 'not made on this restored server; no check may be held against this file';
\o
select 'LIST ' || size || ' bytes' from pg_stat_file('/work/out/times/tables-Rt-built.txt');
