\set ON_ERROR_STOP 1
set search_path = pg_temp, public;
create temp table refs_forms_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_one_source_seed_cursor (kind text primary key, done_at timestamptz);
create temp table asks (id uuid primary key); create temp table comments (id uuid primary key, moved boolean not null); create temp table messages (id uuid primary key, issue_key text);
create temp table artifacts (id uuid primary key); create temp table artifact_versions (artifact_id uuid, markdown text);
create temp table refs_grammar_owed (kind text, id uuid, primary key (kind,id));
create temp table block_grammar_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_decisions_forms_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_decisions_forms_seed_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_store_forms_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_result_forms_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_one_source_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_one_source_seed_owed (kind text, id uuid, primary key (kind,id));
create function pg_temp.end_the_seed() returns trigger language plpgsql as $f$ begin
  insert into refs_one_source_seed_owed select 'artifact', id from artifacts on conflict do nothing;
  update refs_one_source_seed_cursor set done_at = now() where kind = 'artifact'; return null; end $f$;
create trigger end_the_seed before insert on refs_forms_owed for each statement execute function pg_temp.end_the_seed();
insert into artifacts values ('00000000-0000-4000-8000-0000000000d1'); insert into artifact_versions select id, 'x' from artifacts;
\echo == as it is
begin;
insert into refs_one_source_seed_cursor select k, case when k<>'artifact' then now() end from unnest(array['artifact','ask','comment','message']) k;
do $$
declare
  v_waiting bigint;
  v_copied bigint;
  v_unseeded bigint;
begin
  with waiting as (
    select kind, id from refs_grammar_owed
    union
    select kind, id from block_grammar_owed
    union
    select kind, id from refs_decisions_forms_owed
    union
    select kind, id from refs_decisions_forms_seed_owed
    union
    select kind, id from refs_store_forms_owed
    union
    select kind, id from refs_result_forms_owed
    union
    select kind, id from refs_one_source_owed
    union
    select kind, id from refs_one_source_seed_owed
  ), owed as (
    select kind, id from waiting
    union
    select 'comment', c.id from waiting w join comments c on c.id = w.id where w.kind = 'message'
  ), copied as (
    insert into refs_forms_owed (kind, id) select kind, id from owed
    on conflict do nothing
    returning id
  )
  select (select count(*) from owed), (select count(*) from copied) into v_waiting, v_copied;

  -- A server that stopped before its seed of refs_one_source_seed_owed ended can hold texts that no queue
  -- names. Nothing seeds that queue from now on, so each text of a kind the seed did not finish is owed. A
  -- message is read as the comment with its id: the comments that stand are owed here, and a message whose
  -- comment the copy of the posts has not made yet hands its own row over when it is made.
  insert into refs_forms_owed (kind, id)
  select text.kind, text.id from (
    select 'ask' as seeded, 'ask' as kind, id from asks
    union all
    select 'comment', 'comment', id from comments
    union all
    select 'message', 'message', id from messages where issue_key is not null
    union all
    select 'message', 'comment', id from comments where moved
    union all
    select 'artifact', 'artifact', a.id from artifacts a
    where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
  ) text
  where text.seeded = any (array(select seed.kind from refs_one_source_seed_cursor seed where seed.done_at is null))
  on conflict do nothing;
  get diagnostics v_unseeded = row_count;

  if v_waiting + v_unseeded > 0 then
    raise warning '% texts waited in the queues that no build drains from now on: refs_forms_owed held % of them and took %, and it took % that the seed had not reached',
      v_waiting, v_waiting - v_copied, v_copied, v_unseeded;
  end if;
end
$$;

select count(*) filter (where kind='artifact') as document_owed from refs_forms_owed; select count(*) as in_old_queue from refs_one_source_seed_owed;
rollback;
\echo == repaired
begin;
insert into refs_one_source_seed_cursor select k, case when k<>'artifact' then now() end from unnest(array['artifact','ask','comment','message']) k;
do $$
declare
  v_unfinished text[] := array(select kind from refs_one_source_seed_cursor where done_at is null);
  v_waiting bigint;
  v_copied bigint;
  v_unseeded bigint;
begin
  with waiting as (
    select kind, id from refs_grammar_owed
    union
    select kind, id from block_grammar_owed
    union
    select kind, id from refs_decisions_forms_owed
    union
    select kind, id from refs_decisions_forms_seed_owed
    union
    select kind, id from refs_store_forms_owed
    union
    select kind, id from refs_result_forms_owed
    union
    select kind, id from refs_one_source_owed
    union
    select kind, id from refs_one_source_seed_owed
  ), owed as (
    select kind, id from waiting
    union
    select 'comment', c.id from waiting w join comments c on c.id = w.id where w.kind = 'message'
  ), copied as (
    insert into refs_forms_owed (kind, id) select kind, id from owed
    on conflict do nothing
    returning id
  )
  select (select count(*) from owed), (select count(*) from copied) into v_waiting, v_copied;

  -- A server that stopped before its seed of refs_one_source_seed_owed ended can hold texts that no queue
  -- names. Nothing seeds that queue from now on, so each text of a kind the seed did not finish is owed. A
  -- message is read as the comment with its id: the comments that stand are owed here, and a message whose
  -- comment the copy of the posts has not made yet hands its own row over when it is made.
  --
  -- v_unfinished is read before the copy above. The last batch of a kind adds its rows and ends the kind in one
  -- transaction: where it commits before the copy, the copy takes its rows, and where it commits later, the kind
  -- is in v_unfinished.
  insert into refs_forms_owed (kind, id)
  select text.kind, text.id from (
    select 'ask' as seeded, 'ask' as kind, id from asks
    union all
    select 'comment', 'comment', id from comments
    union all
    select 'message', 'message', id from messages where issue_key is not null
    union all
    select 'message', 'comment', id from comments where moved
    union all
    select 'artifact', 'artifact', a.id from artifacts a
    where exists (select from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
  ) text
  where text.seeded = any (v_unfinished)
  on conflict do nothing;
  get diagnostics v_unseeded = row_count;

  if v_waiting + v_unseeded > 0 then
    raise warning '% texts waited in the queues that no build drains from now on: refs_forms_owed held % of them and took %, and it took % that the seed had not reached',
      v_waiting, v_waiting - v_copied, v_copied, v_unseeded;
  end if;
end
$$;

select count(*) filter (where kind='artifact') as document_owed from refs_forms_owed; select count(*) as in_old_queue from refs_one_source_seed_owed;
rollback;
