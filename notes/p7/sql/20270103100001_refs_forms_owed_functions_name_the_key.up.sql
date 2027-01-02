-- Each function that owes a text in refs_forms_owed names the key of the table by its constraint, so it holds before and after
-- 20270103100002 changes the key. refs_grammar_owe_version and refs_grammar_owe_ask_scope owe a changed scope in
-- refs_forms_owed alone: no build from the rollback floor on reads refs_grammar_owed.
--
-- No .down.sql: both definitions work for the release before this one.
create or replace function public.refs_forms_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_forms_owe_version() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values ('artifact', new.artifact_id, now())
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_forms_owe_deleted() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $_$
begin
  insert into refs_forms_owed (kind, id)
  select distinct gone.from_kind, gone.from_id::uuid from gone
  where gone.from_kind in ('comment', 'ask', 'message', 'artifact')
    and gone.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict on constraint refs_forms_owed_pkey do nothing;
  return null;
end;
$_$;

create or replace function public.refs_forms_owe_deleted_block_refs() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'artifact', gone.artifact_id from gone
  where exists (select 1 from artifacts a where a.id = gone.artifact_id)
  on conflict on constraint refs_forms_owed_pkey do nothing;
  return null;
end;
$$;

create or replace function public.refs_forms_owe_deleted_comment_block_refs() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'comment', gone.comment_id from gone
  where exists (select 1 from comments c where c.id = gone.comment_id)
  on conflict on constraint refs_forms_owed_pkey do nothing;
  return null;
end;
$$;

create or replace function public.refs_forms_owe_deleted_ask_block_refs() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'ask', gone.ask_id from gone
  where exists (select 1 from asks k where k.id = gone.ask_id)
  on conflict on constraint refs_forms_owed_pkey do nothing;
  return null;
end;
$$;

create or replace function public.refs_forms_owe_deleted_message_block_refs() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'message', gone.message_id from gone
  where exists (select 1 from messages m where m.id = gone.message_id and m.issue_key is not null)
  on conflict on constraint refs_forms_owed_pkey do nothing;
  return null;
end;
$$;

create or replace function public.document_blocks_owe_asks_added() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from added
  join asks k on k.block_artifact_id = added.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(added.block_id) and k.block_id = added.block_id
  where added.type = any (waiting)
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.document_blocks_owe_asks_gone() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from gone
  join asks k on k.block_artifact_id = gone.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(gone.block_id) and k.block_id = gone.block_id
  where gone.type = any (waiting)
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.document_blocks_owe_asks_moved() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now()
  from (values (old.artifact_id, old.block_id, old.type), (new.artifact_id, new.block_id, new.type))
       moved (artifact_id, block_id, type)
  join asks k on k.block_artifact_id = moved.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(moved.block_id) and k.block_id = moved.block_id
  where moved.type = any (waiting)
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_grammar_owe_version() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into refs_forms_owed (kind, id, enqueued_at) values ('scope', new.artifact_id, now())
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_grammar_owe_ask_scope() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  v_texts uuid[] := '{}';
  v_scopes uuid[] := array_remove(array[new.block_artifact_id, old.block_artifact_id], null);
begin
  if tg_op = 'UPDATE' and old.block_artifact_id is distinct from new.block_artifact_id then
    v_texts := array(
      with recursive thread(id) as (
        select c.id from comments c where c.ask_id = new.id
        union
        select c.id from thread t join comments c on c.reply_to = t.id
      )
      select id from thread);
  end if;
  insert into refs_forms_owed (kind, id, enqueued_at)
  select 'scope', id, now() from unnest(v_scopes) id
  union
  select 'comment', id, now() from unnest(v_texts) id
  on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
