-- 20270101053000_meaning_vectors_item_vector.up.sql: the vector of a message, a part of an ask and an issue inside its row,
-- and a fill that copies these three kinds first and then stops.
--
-- A search by meaning at a past time compares every text of the three kinds. item_vector is the
-- vector that a later release reads for it: a stored copy of embedding with PLAIN storage, so that it stays in the row,
-- two rows to a page, and a scan reads the vectors with the pages. embedding itself stands outside the row
-- and costs three or more pages for each vector. item_vector is null on a document or comment window, whose
-- searches read bits of 136 bytes in the row: with the vector beside them two rows would fill a page
-- in place of about 25. It is null too where the vector is shorter than 0.1 or longer than 1000, which no model of ours
-- makes: half precision rounds those worse than the search allows for, so it compares them by the vector in embeddings.
--
-- id, owner_id and model get MAIN storage. A row of more than 2 kB makes PostgreSQL move its values of more than
-- 24 bytes out of the row, the largest first, until 2 kB or none of them is left. It may not move item_vector, so
-- with their old storage these three texts would go, and each read of them would be a read of TOAST. A
-- larger toast_tuple_target is no way: it would keep embedding in the rows of documents and comments.
--
-- The rewrite below holds ACCESS EXCLUSIVE on meaning_vectors and each partition, which every
-- vector write of the five kinds waits for. So the table is emptied first where its fill has never
-- run: nothing reads the table until the fill is done, and the fill writes each vector again from
-- the start. Never run means not done, at an empty position. Where the fill has begun, the rows stay
-- and the rewrite copies them.
--
-- Where graphs stand, the rewrite builds them again in the same statement, under the same lock, and
-- searches wait for it too. The runner gives a statement 5 minutes. So drop large graphs before this migration:
-- the worker builds a missing graph by itself, with CREATE INDEX CONCURRENTLY.
--
-- A project's own table stands outside meaning_vectors while the server moves the project's vectors into it. The
-- change of meaning_vectors does not reach it, and PostgreSQL attaches no table that lacks the column, so it gets
-- the same change by its name. The server makes such a table under a lock on meaning_vectors, so none
-- appears meanwhile.
--
-- A save that is open at that moment loses its copy with the others, and the fill makes it. The rows of
-- meaning_vectors_repeat_queue stay: each names an owner and no copy, and a mark is worked out from the copies that the
-- pass finds. Each document and comment copy that the fill makes queues its owner again.
--
-- The lock on meaning_vectors_fill comes first. A fill batch locks the fill's row and then writes vectors,
-- so this waits for an open batch, reads the position that it leaves, and keeps the next batch off
-- with nothing in its hands. With a lock on the row alone the next batch would hold the table's ROW SHARE lock while it
-- waits for the row, and the change of that table below would wait for the batch. A save takes no lock on
-- meaning_vectors_fill, and the lock timeout ends this migration's wait for meaning_vectors before PostgreSQL looks for
-- a deadlock, so the second lock ends nobody's save.
--
-- A batch that waits for that lock goes on with the function of the release before, in the order before. So a
-- fill that is not done is paused here: the batch reads that and ends. Somebody resumes the fill after the deployment.
--
-- meaning_vectors_fill_order() is the order in which the fill takes the kinds, in this one place: the
-- fill and meaning_vectors_kind_filled read it. A fill that began in the order before, which took comments and
-- documents second and third, goes back to the issues, since at its position in the new order they and the
-- messages would count as copied. It then compares the comments and documents once more, and writes none that is right.
--
-- pause_before names a kind before which the fill pauses itself, once: the batch that would go on to
-- that kind sets paused and clears pause_before with the new position. Here it is comment_block where the fill is
-- not done, so the three kinds, one in fifty of production's vectors, can be copied by themselves and a later
-- release reads them at once (meaning_vectors_kind_filled), and the other two wait for the next resume.
--
-- The release before names its columns in each write of both tables and calls
-- meaning_vectors_fill_batch by its name, so it runs beside this migration: a generated column and a
-- storage setting need nothing of a writer, and the partitions that it makes take both from the parent
-- (like … including all).
--
-- Rollback: 20270101053000_meaning_vectors_item_vector.down.sql.
set local lock_timeout = '500ms';
lock table public.meaning_vectors_fill in access exclusive mode;

do $$
declare
  v_never_run boolean;
begin
  select not f.done and f.kind = '' and f.id = '' into v_never_run
    from public.meaning_vectors_fill f where f.singleton;
  if v_never_run then
    truncate public.meaning_vectors;
  end if;
end;
$$;

alter table public.meaning_vectors
  alter column id set storage main,
  alter column owner_id set storage main,
  alter column model set storage main,
  -- The generated column makes the one rewrite the header weighs, over no row where the fill has
  -- never run.
  -- squawk-ignore adding-field-with-default
  add column item_vector public.halfvec(1536) storage plain generated always as (
    case when kind in ('issue', 'ask_part', 'message_block') and public.l2_norm(embedding) between 0.1 and 1000 then embedding end) stored;

do $$
declare
  v_table regclass;
begin
  for v_table in
    select c.oid from pg_catalog.pg_class c
     where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and not c.relispartition
       and c.relname ~ '^meaning_vectors_p_[a-z0-9]+$'
  loop
    execute format($change$
      alter table %s
        alter column id set storage main,
        alter column owner_id set storage main,
        alter column model set storage main,
        add column item_vector public.halfvec(1536) storage plain generated always as (
          case when kind in ('issue', 'ask_part', 'message_block') and public.l2_norm(embedding) between 0.1 and 1000 then embedding end) stored
    $change$, v_table);
  end loop;
end;
$$;

alter table public.meaning_vectors_fill add column pause_before text;

update public.meaning_vectors_fill
   set paused = true,
       pause_before = 'comment_block',
       kind = case when kind in ('comment_block', 'document_block') then 'issue' else kind end,
       id = case when kind in ('comment_block', 'document_block') then '' else id end
 where not done;

create function public.meaning_vectors_fill_order() returns text[]
language sql immutable parallel safe as $$
  select array['ask_part', 'issue', 'message_block', 'comment_block', 'document_block']
$$;

create function public.meaning_vectors_kind_filled(p_kind text) returns boolean
language sql stable parallel safe as $$
  select coalesce((
    select f.done or array_position(public.meaning_vectors_fill_order(), f.kind)
                     > array_position(public.meaning_vectors_fill_order(), p_kind)
      from public.meaning_vectors_fill f where f.singleton), false)
$$;

create or replace function public.meaning_vectors_fill_batch(p_limit integer)
returns table (written bigint, done boolean, paused boolean)
language plpgsql as $$
declare
  p public.meaning_vectors_fill%rowtype;
  v_kinds text[];
  v_ids text[];
  v_valid_kinds text[];
  v_valid_ids text[];
  v_refused bigint;
  v_next_kind text;
  v_written bigint;
  v_order constant text[] := public.meaning_vectors_fill_order();
  v_pause boolean;
begin
  if p_limit <= 0 then raise exception 'meaning vector fill batch size must be positive'; end if;
  select * into strict p from public.meaning_vectors_fill where singleton for update;
  if p.done or p.paused then
    return query select 0::bigint, p.done, p.paused;
    return;
  end if;
  if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector fill requires read committed isolation' using errcode = '25001';
  end if;
  if p.kind = '' then p.kind := v_order[1]; end if;
  if array_position(v_order, p.kind) is null then
    raise exception 'unknown meaning vector fill kind %', p.kind;
  end if;
  select array_agg(b.kind order by b.kind, b.id), array_agg(b.id order by b.kind, b.id)
    into v_kinds, v_ids
    from (
      select e.kind, e.id from public.embeddings e
       where e.kind = p.kind and e.id > p.id
       order by e.id limit p_limit
    ) b;
  if v_kinds is null then
    v_next_kind := v_order[array_position(v_order, p.kind) + 1];
    if v_next_kind is null then
      update public.meaning_vectors_fill set done = true where singleton;
      return query select 0::bigint, true, false;
    else
      v_pause := p.pause_before is not distinct from v_next_kind;
      update public.meaning_vectors_fill
         set kind = v_next_kind, id = '', paused = v_pause, pause_before = nullif(p.pause_before, v_next_kind)
       where singleton;
      return query select 0::bigint, false, v_pause;
    end if;
    return;
  end if;
  select array_agg(e.kind order by e.kind, e.id), array_agg(e.id order by e.kind, e.id)
    into v_valid_kinds, v_valid_ids
    from unnest(v_kinds, v_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
   where e.embedding is not null and e.model is not null;
  -- Try each owner's key exclusively, without waiting. Writers hold it shared, so a busy owner
  -- ends the batch at once; a writer arriving later waits until the copy commits and then syncs.
  -- Unlike a source row lock, this does not clear the source page's all-frozen bit.
  if v_valid_kinds is not null then
    select count(*) filter (where not l.held) into v_refused from (
      select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || o.kind || '/' || o.owner, 0)) as held
        from (select distinct k.kind, split_part(k.id, '#', 1) as owner
                from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)) o
    ) l;
    if v_refused <> 0 then
      raise exception 'meaning vector fill span has a key a writer holds' using errcode = '55P03';
    end if;
  end if;
  insert into public.meaning_vectors as v (project_key, kind, id, owner_id, author_kind, model, embedding)
  select o.project_key, e.kind, e.id, o.owner_id, o.author_kind,
         e.model, e.embedding::public.halfvec(1536)
    from unnest(v_valid_kinds, v_valid_ids) as k(kind, id)
    join public.embeddings e on e.kind = k.kind and e.id = k.id
    cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
   where e.embedding is not null and e.model is not null
  on conflict (project_key, kind, id) do update
     set model = excluded.model, embedding = excluded.embedding,
         owner_id = excluded.owner_id, author_kind = excluded.author_kind
   where (v.model, v.embedding, v.owner_id, v.author_kind) is distinct from
         (excluded.model, excluded.embedding, excluded.owner_id, excluded.author_kind);
  get diagnostics v_written = row_count;
  update public.meaning_vectors_fill
     set kind = v_kinds[array_length(v_kinds, 1)], id = v_ids[array_length(v_ids, 1)]
   where singleton;
  return query select v_written, false, false;
end;
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (item_vector) on public.meaning_vectors to dispatch_reader;
    grant select (pause_before) on public.meaning_vectors_fill to dispatch_reader;
  end if;
end
$$;
