-- 20261230193000_command_bar_follows_graph.up.sql - the graph is the one source of who asked the
-- command bar, when, in which project and in which conversation.
--
-- graph_nodes and graph_tuples hold each fact. going_requests and going_runs repeat a few of them,
-- because a list, a limit or a rule on who may read a row needs them there.
-- - The derivation (going_request_copies, going_run_copies) is the only SQL that computes a repeated
--   value. The fill, the guard and the comparison of 20261230193001 all call it.
-- - The fill (item_fill) replaces a null at the insert and leaves a given value alone, because a
--   server of the release before gives every value itself. It sorts before zz_row_security_stamp,
--   which makes the row's protection keys from the filled values.
-- - The guard compares at the end of the transaction, because a server of the release before writes a
--   queued run before its node. It first takes a lock on the item's id (going_copies_lock) and reads
--   the row and the graph in the next statements. Each transaction that changes one side runs the
--   guard after its change and keeps that lock until it ends, so the second of two such transactions
--   sees what the first committed.
-- - The lock is on the id, because neither the row nor the node can stand for it: one that is not
--   committed yet is invisible to another transaction, and a lock on one that another transaction
--   replaces meanwhile holds nothing. The guard locks neither, so it waits for another guard alone.
-- - The guard refuses a transaction that is not READ COMMITTED. Under a fixed snapshot the next
--   statement reads what the first one read, so the guard would miss what another transaction
--   committed. Each connection of the server is READ COMMITTED.
-- - A derivation takes only a node of its own source, so one node has a row in one table at most.
--
-- The graph states a run's conversation two times, in the node and as a fact. The derivation gives
-- none where the two differ, and no login where the author is not a person, so the guard refuses the
-- row then.
--
-- The conditions of the triggers on graph_nodes and graph_tuples stand in the triggers themselves:
-- every save writes those tables, and PostgreSQL calls and queues nothing where a condition is false.
--
-- The messages begin with the constraint's name, because some logs of the server hold the text alone.
--
-- A trigger takes no lock that stops a read. The locks are taken together and never waited for,
-- because every save writes the two tables of the graph.
lock table public.going_requests, public.going_runs, public.graph_nodes, public.graph_tuples
  in share row exclusive mode nowait;

-- The short answers and their parts in the shape of going_requests and going_events. An id is the
-- node's text, so that a read by it uses the key of the graph. A new part has the highest seq.
-- going_request_nodes also holds the answers that are gone, because their row can outlive their state.
-- card_person trims the white space of Unicode and lowers the letters of ASCII alone, as the server
-- does (model.CanonicalLogin).
create view public.going_request_nodes with (security_invoker = true) as
select node.id, node.state, node.made_by as author, coalesce(node.project_key, '') as project,
  node.attributes ->> 'words' as words, node.made_at as created_at,
  (node.attributes ->> 'ends_at')::timestamptz as ends_at,
  coalesce(lower(btrim(case when node.made_by ->> 'kind' = 'user' then node.made_by ->> 'id' else node.made_by ->> 'owner' end,
      E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C"),
    coalesce(node.made_by ->> 'kind', '') || ':' || coalesce(node.made_by ->> 'id', '')) as card_person
from public.graph_nodes node
where node.kind = 'interaction' and node.attributes ->> 'source' = 'going_requests';

create view public.going_request_facts with (security_invoker = true) as
select id, author, project, words, created_at, ends_at, card_person
from public.going_request_nodes where state <> 'gone';

create view public.going_request_parts with (security_invoker = true) as
select fact.from_id as request_id, (part.value ->> 'sequence')::integer as sequence,
  part.value ->> 'name' as name, part.value -> 'data' as data, fact.at as created_at, fact.seq
from public.graph_tuples fact
cross join lateral (select fact.to_id::jsonb as value) part
where fact.from_kind = 'interaction' and fact.kind = 'frame' and fact.to_kind = 'value' and fact.asserted;

create function public.going_request_copies(id uuid) returns table (author jsonb, project text)
language sql stable as $$
  select node.author, node.project from public.going_request_nodes node where node.id = $1::text
$$;

create function public.going_run_copies(id uuid)
returns table (author_login text, created_at timestamptz, conversation_id uuid)
language sql stable as $$
  select case when node.made_by ->> 'kind' = 'user' then node.made_by ->> 'id' end, node.made_at,
    case when node.attributes ->> 'conversation' = stated.conversation
      and stated.conversation ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
      then stated.conversation::uuid end
  from public.graph_nodes node
  left join lateral (
    select case when fact.asserted then fact.to_id end as conversation
    from public.graph_tuples fact
    where fact.from_kind = 'interaction' and fact.from_id = node.id
      and fact.kind = 'conversation' and fact.to_kind = 'value'
    order by fact.seq desc limit 1
  ) stated on true
  where node.kind = 'interaction' and node.id = $1::text and node.attributes ->> 'source' = 'going_runs'
$$;

create function public.going_requests_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.going_request_copies(new.id);
  new.author := coalesce(new.author, copies.author);
  new.project := coalesce(new.project, copies.project);
  return new;
end
$$;
revoke all on function public.going_requests_fill() from public;

create function public.going_runs_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.going_run_copies(new.id);
  new.author_login := coalesce(new.author_login, copies.author_login);
  new.created_at := coalesce(new.created_at, copies.created_at);
  new.conversation_id := coalesce(new.conversation_id, copies.conversation_id);
  return new;
end
$$;
revoke all on function public.going_runs_fill() from public;

create function public.going_copies_lock(guard text, item uuid) returns void
language plpgsql set search_path = pg_catalog as $$
declare
  isolation text := current_setting('transaction_isolation');
begin
  if isolation <> 'read committed' then
    raise exception '%: the guard requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss a write that another transaction committed', guard, isolation
      using errcode = 'object_not_in_prerequisite_state', constraint = guard;
  end if;
  perform pg_advisory_xact_lock(hashtextextended('interaction:' || item, 0));
end
$$;
revoke all on function public.going_copies_lock(text, uuid) from public;

create function public.going_request_guard(request uuid) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  perform public.going_copies_lock('going_requests_follow_graph', request);
  select r.author, r.project into held from public.going_requests r where r.id = request;
  if not found then
    return false;
  end if;
  select * into copies from public.going_request_copies(request);
  if not found then
    raise exception 'going_requests_follow_graph: short answer % has no node', request
      using errcode = 'check_violation', table = 'going_requests', constraint = 'going_requests_follow_graph';
  end if;
  if (held.author, held.project) is distinct from (copies.author, copies.project) then
    raise exception 'going_requests_follow_graph: short answer % differs from the graph: %', request,
      concat_ws(', ', case when held.author is distinct from copies.author then 'author' end,
        case when held.project is distinct from copies.project then 'project' end)
      using errcode = 'check_violation', table = 'going_requests', constraint = 'going_requests_follow_graph';
  end if;
  return true;
end
$$;
revoke all on function public.going_request_guard(uuid) from public;

create function public.going_run_guard(run uuid) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  perform public.going_copies_lock('going_runs_follow_graph', run);
  select r.author_login, r.created_at, coalesce(r.conversation_id, r.id) as conversation_id into held
  from public.going_runs r where r.id = run;
  if not found then
    return false;
  end if;
  select * into copies from public.going_run_copies(run);
  if not found then
    raise exception 'going_runs_follow_graph: queued run % has no node', run
      using errcode = 'check_violation', table = 'going_runs', constraint = 'going_runs_follow_graph';
  end if;
  if (held.author_login, held.created_at, held.conversation_id)
    is distinct from (copies.author_login, copies.created_at, copies.conversation_id) then
    raise exception 'going_runs_follow_graph: queued run % differs from the graph: %', run,
      concat_ws(', ', case when held.author_login is distinct from copies.author_login then 'author_login' end,
        case when held.created_at is distinct from copies.created_at then 'created_at' end,
        case when held.conversation_id is distinct from copies.conversation_id then 'conversation_id' end)
      using errcode = 'check_violation', table = 'going_runs', constraint = 'going_runs_follow_graph';
  end if;
  return true;
end
$$;
revoke all on function public.going_run_guard(uuid) from public;

create function public.going_requests_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_request_guard(new.id);
  return null;
end
$$;
revoke all on function public.going_requests_guard() from public;

create function public.going_runs_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_run_guard(new.id);
  return null;
end
$$;
revoke all on function public.going_runs_guard() from public;

create function public.interaction_guard(interaction text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if interaction !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return;
  end if;
  perform public.going_request_guard(interaction::uuid);
  perform public.going_run_guard(interaction::uuid);
end
$$;
revoke all on function public.interaction_guard(text) from public;

create function public.graph_nodes_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if old.kind = 'interaction' then
    perform public.interaction_guard(old.id);
  end if;
  if tg_op = 'UPDATE' then
    if new.kind = 'interaction' and (old.kind, old.id) is distinct from (new.kind, new.id) then
      perform public.interaction_guard(new.id);
    end if;
  end if;
  return null;
end
$$;
revoke all on function public.graph_nodes_interaction_guard() from public;

create function public.graph_tuples_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    if old.from_kind = 'interaction' then
      perform public.interaction_guard(old.from_id);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.from_kind = 'interaction' then
      perform public.interaction_guard(new.from_id);
    end if;
  end if;
  return null;
end
$$;
revoke all on function public.graph_tuples_interaction_guard() from public;

create trigger item_fill before insert on public.going_requests
  for each row when (new.author is null or new.project is null)
  execute function public.going_requests_fill();
create constraint trigger item_guard_insert after insert on public.going_requests
  deferrable initially deferred for each row
  execute function public.going_requests_guard();
create constraint trigger item_guard_update after update on public.going_requests
  deferrable initially deferred for each row
  when ((old.id, old.author, old.project) is distinct from (new.id, new.author, new.project))
  execute function public.going_requests_guard();

create trigger item_fill before insert on public.going_runs
  for each row when (new.author_login is null or new.created_at is null or new.conversation_id is null)
  execute function public.going_runs_fill();
create constraint trigger item_guard_insert after insert on public.going_runs
  deferrable initially deferred for each row
  execute function public.going_runs_guard();
create constraint trigger item_guard_update after update on public.going_runs
  deferrable initially deferred for each row
  when ((old.id, old.author_login, old.created_at, old.conversation_id)
    is distinct from (new.id, new.author_login, new.created_at, new.conversation_id))
  execute function public.going_runs_guard();

create constraint trigger interaction_guard_update after update on public.graph_nodes
  deferrable initially deferred for each row
  when ((old.kind = 'interaction' or new.kind = 'interaction')
    and (old.kind, old.id, old.made_by, old.made_at, old.project_key, old.attributes ->> 'source', old.attributes ->> 'conversation')
      is distinct from
      (new.kind, new.id, new.made_by, new.made_at, new.project_key, new.attributes ->> 'source', new.attributes ->> 'conversation'))
  execute function public.graph_nodes_interaction_guard();
create constraint trigger interaction_guard_delete after delete on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind = 'interaction')
  execute function public.graph_nodes_interaction_guard();

create constraint trigger interaction_guard_insert after insert on public.graph_tuples
  deferrable initially deferred for each row
  when (new.from_kind = 'interaction' and new.kind = 'conversation')
  execute function public.graph_tuples_interaction_guard();
create constraint trigger interaction_guard_update after update on public.graph_tuples
  deferrable initially deferred for each row
  when (((old.from_kind = 'interaction' and old.kind = 'conversation')
      or (new.from_kind = 'interaction' and new.kind = 'conversation'))
    and (old.from_kind, old.from_id, old.kind, old.to_kind, old.to_id, old.asserted, old.seq)
      is distinct from (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.asserted, new.seq))
  execute function public.graph_tuples_interaction_guard();
create constraint trigger interaction_guard_delete after delete on public.graph_tuples
  deferrable initially deferred for each row
  when (old.from_kind = 'interaction' and old.kind = 'conversation')
  execute function public.graph_tuples_interaction_guard();

grant select (id, state, author, project, words, created_at, ends_at, card_person) on public.going_request_nodes to dispatch_reader;
grant select (id, author, project, words, created_at, ends_at, card_person) on public.going_request_facts to dispatch_reader;
grant select (request_id, sequence, name, data, created_at, seq) on public.going_request_parts to dispatch_reader;
