/* read only: the list of the saved server held against the server as it stands, line by line
beside the loaded copy */
\pset tuples_only on
\pset format unaligned
\if :{?about}
\else
\set about '/work/tmp/restored/about.txt'
\endif
with saved as (select line from regexp_split_to_table(pg_read_file(:'about'), E'\n') line where line ~ '^(SERVER|DATABASE|SETTING) ' and line !~ '^SETTING (port|listen_addresses|unix_socket_[a-z]+|transaction_[a-z_]+)='),
now as (
  select 'SERVER ' || version() as line
  union all select concat_ws(' ', 'DATABASE', datname, datlocprovider, datcollate, datctype, coalesce(datcollversion, 'none'), coalesce(pg_database_collation_actual_version(oid), 'none')) from pg_database
  union all select 'SETTING ' || name || '=' || setting from pg_settings where source in ('command line', 'configuration file', 'override') and name !~ '(file|directory|path)' and name !~ '^(port|listen_addresses|unix_socket_[a-z]+|transaction_[a-z_]+)$'),
gone as (select line from saved except select line from now), come as (select line from now except select line from saved)
select format('HELD the server: %s lines saved, %s now, %s only saved, %s only now', (select count(*) from saved), (select count(*) from now), (select count(*) from gone), (select count(*) from come))
union all (select 'ONLY SAVED ' || line from gone order by line) union all (select 'ONLY NOW ' || line from come order by line);
\c z_base_Rt
with saved as (select line from regexp_split_to_table(pg_read_file(:'about'), E'\n') line where line ~ '^(EXTENSION|RELATION|COUNT) z_base_Rt '),
now as (
  select concat_ws(' ', 'EXTENSION', current_database(), extname, extversion) as line from pg_extension
  union all select concat_ws(' ', 'RELATION', current_database(), c.relkind, n.nspname || '.' || c.relname, pg_relation_size(c.oid), c.reltuples::bigint) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('r', 'i', 'm', 't') and n.nspname !~ '^pg_(temp|toast_temp)'
  union all select concat_ws(' ', 'COUNT', current_database(), 'schema_migrations', count(*)) from public.schema_migrations
  union all select concat_ws(' ', 'COUNT', current_database(), 'search_text_versions', count(*)) from public.search_text_versions
  union all select concat_ws(' ', 'COUNT', current_database(), 'embeddings', count(*)) from public.embeddings
  union all select concat_ws(' ', 'COUNT', current_database(), 'events', count(*)) from public.events),
gone as (select line from saved except select line from now), come as (select line from now except select line from saved)
select format('HELD %s: %s lines saved, %s now, %s only saved, %s only now', current_database(), (select count(*) from saved), (select count(*) from now), (select count(*) from gone), (select count(*) from come))
union all (select 'ONLY SAVED ' || line from gone order by line limit 150) union all (select 'ONLY NOW ' || line from come order by line limit 150);
\c z_kept_Rt
with saved as (select line from regexp_split_to_table(pg_read_file(:'about'), E'\n') line where line ~ '^(EXTENSION|RELATION|COUNT) z_kept_Rt '),
now as (
  select concat_ws(' ', 'EXTENSION', current_database(), extname, extversion) as line from pg_extension
  union all select concat_ws(' ', 'RELATION', current_database(), c.relkind, n.nspname || '.' || c.relname, pg_relation_size(c.oid), c.reltuples::bigint) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relkind in ('r', 'i', 'm', 't') and n.nspname !~ '^pg_(temp|toast_temp)'
  union all select concat_ws(' ', 'COUNT', current_database(), 'schema_migrations', count(*)) from public.schema_migrations
  union all select concat_ws(' ', 'COUNT', current_database(), 'search_text_versions', count(*)) from public.search_text_versions
  union all select concat_ws(' ', 'COUNT', current_database(), 'embeddings', count(*)) from public.embeddings
  union all select concat_ws(' ', 'COUNT', current_database(), 'events', count(*)) from public.events),
gone as (select line from saved except select line from now), come as (select line from now except select line from saved)
select format('HELD %s: %s lines saved, %s now, %s only saved, %s only now', current_database(), (select count(*) from saved), (select count(*) from now), (select count(*) from gone), (select count(*) from come))
union all (select 'ONLY SAVED ' || line from gone order by line limit 150) union all (select 'ONLY NOW ' || line from come order by line limit 150);
