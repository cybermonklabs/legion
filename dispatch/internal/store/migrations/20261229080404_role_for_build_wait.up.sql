-- A transaction that was open when dispatch_role_for_build was replaced keeps the role that it began with. It would meet
-- the rights and policies of later files as dispatch_app, and they would refuse a save that it is about to make. So the
-- release waits here for each such transaction, for as long as a write may run (contracts.IdempotencyRunLimit). Then it
-- fails: the release before serves on, and the next try starts again with this file. The wait locks no table.
--
-- No connection says whether it serves a request. So each transaction of the server's login counts that began by the
-- time the function was replaced. A backup and the vacuum of the embeddings' index can run for longer, and never take a
-- request's role, so these two do not count.
--
-- The row of the file before this one says when that file's transaction began. It committed within five minutes, the
-- runner's bound on a statement. A transaction that began later than that asked the new function, also where this file
-- runs a second time.
--
-- PostgreSQL shows no start of a transaction during which track_activities was off, also once it is on again. So a session
-- that is in a transaction, as its virtualxid lock says, and shows no start counts too, unless it connected later. A
-- session between two transactions shows none either, and can begin one before the locks are read. So the lock has to
-- stand before the read of the activity as well.
--
-- A warning names the transactions when the wait begins, since a deployment can end the server before the error comes.
-- Neither text names a query, which can hold private words.
set local statement_timeout = '11min';
do $$
declare
  wait_end constant timestamptz := clock_timestamp() + interval '10 minutes';
  replaced constant timestamptz := least(transaction_timestamp(),
    (select applied_at + interval '5 minutes' from public.schema_migrations where version = 20261229080403));
  still_open bigint;
  oldest text;
  named text;
  warned boolean := false;
  open_before text[];
begin
  loop
    open_before := array(select virtualtransaction from pg_catalog.pg_locks where locktype = 'virtualxid');
    select count(*), case when bool_or(xact_start is null) then 'an unknown time' else date_trunc('second', clock_timestamp() - min(xact_start))::text end,
        string_agg(format('process %s, begun at %s, application "%s", %s', pid,
          coalesce(date_trunc('second', xact_start)::text, 'a time that PostgreSQL does not show'), application_name, state),
          '; ' order by xact_start nulls first, pid)
      into still_open, oldest, named
    from pg_catalog.pg_stat_activity
    where datname = current_database() and usename = session_user and pid <> pg_backend_pid()
      and (xact_start < replaced
        or xact_start is null and backend_start < replaced
          and pid in (select held.pid from pg_catalog.pg_locks held
            where held.locktype = 'virtualxid' and held.virtualtransaction = any(open_before)))
      and split_part(application_name, '/', -1) not in ('pg_dump', 'dispatch-hnsw-freeze');
    exit when still_open = 0;
    if not warned then
      raise warning 'the release waits, at most 10 minutes: % open transaction(s) may still work as dispatch_app, the oldest for %: %', still_open, oldest, named;
      warned := true;
    end if;
    if clock_timestamp() >= wait_end then
      raise exception '% open transaction(s) may still work as dispatch_app, the oldest for %: %', still_open, oldest, named
        using hint = 'Start the release again once they have ended. One that does not end by itself ends with select pg_terminate_backend(<process>).';
    end if;
    perform pg_sleep(0.05);
    perform pg_stat_clear_snapshot();
  end loop;
end
$$;
