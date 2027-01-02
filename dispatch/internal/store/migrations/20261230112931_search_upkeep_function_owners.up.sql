-- 20261230112931_search_upkeep_function_owners.up.sql: a write leaves the same work to search's worker, whoever makes it.
--
-- The mark functions read whether marks are written at all (search_upkeep_state), and then the issues, documents and
-- stored vectors that a write concerns. With the rights of the writer they miss each row that a row policy hides from
-- the writer. Where that is the state's one row, the write leaves no mark, search keeps the old text for good, and no
-- error says so. So they run as their owner. They answer nothing to the writer.
--
-- embedding_windows_enqueue and search_upkeep_touch_slots are no trigger functions: a request calls them itself.
-- embedding_windows_dequeue is the delete that follows them, so that a request needs no right on embedding_queue. The
-- other functions that these call keep the rights of their callers. So does search_upkeep_slot, which reads no row,
-- because PostgreSQL inlines no function that runs as its owner.
--
-- search_path names public before pg_temp, so each table in their texts is the one in public.
--
-- The three looks for a role's right, an open transaction's trigger and a trigger on another role's table are those of
-- 20261229060001_check_scope_trigger_owners, which has their reasons.
--
-- Only functions change. That locks no table. A server of the release before deletes from embedding_queue itself, which it
-- still may as the tables' owner, so it serves beside this file, and an image rollback needs nothing.

do $bindings$
declare
  open_rights text;
  unfinished text;
  foreign_triggers text;
begin
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('this migration needs read committed: under %s it would miss a trigger that is committed while it runs',
        current_setting('transaction_isolation'));
  end if;

  select string_agg(format('%s may execute public.%I()',
           case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, p.proname),
           '; ' order by p.proname, held.grantee)
    into open_rights
    from pg_catalog.pg_proc p
    cross join lateral pg_catalog.aclexplode(coalesce(p.proacl, pg_catalog.acldefault('f', p.proowner))) held
   where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
     and held.privilege_type = 'EXECUTE' and held.grantee <> p.proowner
     and (held.grantee <> 0 or p.proname in (
       'search_upkeep_artifact_versions_mark', 'search_upkeep_artifacts_mark', 'search_upkeep_count_rows',
       'search_upkeep_embedding_rows', 'search_upkeep_issues_mark', 'search_upkeep_off',
       'search_upkeep_preserve_truncated_markdown', 'search_upkeep_queue_truncate_refused', 'search_upkeep_truncated'));
  if open_rights is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a role that may execute a trigger function can make a trigger that runs the role''s own code as %I: %s; revoke each such right, then migrate again',
        current_user, open_rights);
  end if;

  select string_agg(format('%s holds a lock on table %s',
           case when session.pid is not null then format('process %s of %s', session.pid, quote_ident(session.usename))
             when prepared.gid is not null then format('the prepared transaction %L of %s', prepared.gid, quote_ident(prepared.owner))
             else 'an unknown transaction' end,
           held.relation::regclass), '; ' order by held.pid, held.virtualtransaction, held.relation)
    into unfinished
    from pg_catalog.pg_locks held
    left join pg_catalog.pg_class locked on locked.oid = held.relation
    left join pg_catalog.pg_stat_activity session on session.pid = held.pid
    left join lateral (
      select p.gid, p.owner from pg_catalog.pg_prepared_xacts p
        join pg_catalog.pg_locks own on own.locktype = 'transactionid' and own.transactionid = p.transaction
       where held.pid is null and own.virtualtransaction = held.virtualtransaction) prepared on true
   where held.locktype = 'relation' and held.mode = 'ShareRowExclusiveLock' and held.granted
     and held.database = (select oid from pg_catalog.pg_database where datname = current_database())
     and held.pid is distinct from pg_backend_pid()
     and pg_catalog.pg_get_userbyid(locked.relowner) is distinct from current_user;
  if unfinished is not null then
    raise exception using errcode = 'lock_not_available',
      message = format('an open transaction can have made a trigger that would run its owner''s code as %I: %s; if one does not end by itself, end its session or roll the prepared transaction back, then migrate again',
        current_user, unfinished);
  end if;

  select string_agg(format('%I on %I.%I, which %I owns, runs public.%I()',
           t.tgname, n.nspname, c.relname, pg_catalog.pg_get_userbyid(c.relowner), p.proname),
           '; ' order by n.nspname, c.relname, t.tgname)
    into foreign_triggers
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    join pg_catalog.pg_proc p on p.oid = t.tgfoid
   where p.pronamespace = 'public'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner) <> current_user;
  if foreign_triggers is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('a trigger on a table that %I does not own could run its owner''s code as %I: %s; remove each such trigger, then migrate again',
        current_user, current_user, foreign_triggers);
  end if;
end
$bindings$;

alter function public.embedding_windows_enqueue(text, text, jsonb) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_artifact_versions_mark() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_artifacts_mark() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_count_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_embedding_rows() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_issues_mark() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_off() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_preserve_truncated_markdown() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_queue_truncate_refused() security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_touch_slots(int[]) security definer set search_path = pg_catalog, public, pg_temp;
alter function public.search_upkeep_truncated() security definer set search_path = pg_catalog, public, pg_temp;

create function public.embedding_windows_dequeue(p_kind text, p_owner text, p_kept text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.embedding_queue
  where kind = p_kind and split_part(id, '#', 1) = p_owner and id <> all(p_kept);
end $$;

revoke execute on function public.embedding_windows_dequeue(text, text, text[]) from public;
grant execute on function public.embedding_windows_dequeue(text, text, text[]) to dispatch_app;
