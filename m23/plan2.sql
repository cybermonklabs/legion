\set ON_ERROR_STOP 1
set search_path = pg_temp;
create temp table refs_forms_owed (kind text, id uuid, primary key (kind,id));
create temp table comments (id uuid primary key, moved boolean not null);
insert into comments select gen_random_uuid(), n%20=0 from generate_series(1,200000) n; analyze comments;
create temp table refs_grammar_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table block_grammar_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_decisions_forms_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_decisions_forms_seed_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_store_forms_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_result_forms_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_one_source_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
create temp table refs_one_source_seed_owed (kind text, id uuid, enqueued_at timestamptz default now(), primary key (kind,id));
insert into refs_grammar_owed select 'message', id from comments where moved limit 5; insert into refs_grammar_owed select 'comment', id from comments where not moved limit 5;
\echo == queues never analyzed
begin;
explain (analyze, costs off, timing off, summary on, buffers off)   with waiting as (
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
  select (select count(*) from owed), (select count(*) from copied);

rollback;
analyze refs_grammar_owed;
analyze block_grammar_owed;
analyze refs_decisions_forms_owed;
analyze refs_decisions_forms_seed_owed;
analyze refs_store_forms_owed;
analyze refs_result_forms_owed;
analyze refs_one_source_owed;
analyze refs_one_source_seed_owed;
\echo == queues analyzed
explain (analyze, costs off, timing off, summary on, buffers off)   with waiting as (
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
  select (select count(*) from owed), (select count(*) from copied);

