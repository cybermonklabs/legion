create function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.transaction_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    if not exists (select from pg_catalog.pg_locks held join pg_catalog.pg_locks waits using (pid)
      where held.locktype = 'advisory' and held.granted and not waits.granted
        and held.classid = 1128811338 and held.objid = 1380860236 and held.objsubid = 1
        and held.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())) then
      perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    end if;
  end;
  return null;
end
$$;
