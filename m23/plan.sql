\set ON_ERROR_STOP 1
set search_path = pg_temp;
create temp table refs_forms_owed (kind text, id uuid, primary key (kind,id));
create temp table refs_one_source_seed_cursor (kind text primary key, done_at timestamptz);
create temp table asks (id uuid primary key); create temp table comments (id uuid primary key, moved boolean not null);
create temp table messages (id uuid primary key, issue_key text); create temp table artifacts (id uuid primary key);
create temp table artifact_versions (artifact_id uuid, markdown text); create index on artifact_versions (artifact_id);
insert into asks select gen_random_uuid() from generate_series(1,2000); insert into comments select gen_random_uuid(), n%20=0 from generate_series(1,20000) n;
insert into messages select gen_random_uuid(), 'A-1' from generate_series(1,2000); insert into artifacts select gen_random_uuid() from generate_series(1,5000);
insert into artifact_versions select id,'x' from artifacts; analyze asks; analyze comments; analyze messages; analyze artifacts; analyze artifact_versions;
insert into refs_one_source_seed_cursor select k, now() from unnest(array['artifact','ask','comment','message']) k;
select version();
\echo == all four kinds done
explain (analyze, costs off, timing off, summary off)   insert into refs_forms_owed (kind, id)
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

\echo == control: comment not done
update refs_one_source_seed_cursor set done_at = null where kind = 'comment';
explain (analyze, costs off, timing off, summary off)   insert into refs_forms_owed (kind, id)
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
