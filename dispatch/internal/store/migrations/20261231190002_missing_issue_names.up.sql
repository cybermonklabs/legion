-- The daemon names the tree of an issue, and a session's title names the issue that it works on. Nothing checks either
-- name, so a row can hold the name of an issue that nobody stores. Such a row takes the marker '!': under the row
-- policies nobody reads it once something is private, and it is missing from the numbers of its project for everybody
-- until it is written again with the issue there. Where no policy judges a request, nothing changes. The key is finished all the same, because one write
-- stores the figures of every project, and a refused row would hold back all of them.
--
-- The key fill passes over a row whose key is finished, so the updates have the new stamps judge the finished rows that
-- name no issue. They change no other column. The lock keeps out a write that still runs an earlier stamp.
set local lock_timeout = '500ms';
lock table "public"."issue_facts",
  "public"."issue_filings"
  in share row exclusive mode nowait;
create or replace function public.issue_facts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.issue_facts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.root_key is distinct from old.root_key); copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((nullif(t.root_key, '') is not null and not (exists (select from public.issues p where p.key = t.root_key))), false);
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_2_exists;
end if;
end if;
if true then
if (nullif(t.root_key, '')) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = nullif(t.root_key, '')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.issue_facts_row_security_stamp() from public;
create or replace function public.issue_filings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.issue_filings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := (new.issue_key is distinct from old.issue_key or new.filer_issue is distinct from old.filer_issue or new.root_key is distinct from old.root_key); copy_replacing := false; was_unfilled := (old.project_key is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((nullif(t.filer_issue, '') is not null and not (exists (select from public.issues p where p.key = t.filer_issue)) or nullif(t.root_key, '') is not null and not (exists (select from public.issues p where p.key = t.root_key))), false);
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_3_exists;
end if;
end if;
if true then
if (nullif(t.filer_issue, '')) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = nullif(t.filer_issue, '')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_1_values, source_fact_4_exists;
end if;
end if;
if true then
if (nullif(t.root_key, '')) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = nullif(t.root_key, '')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_2_present, source_fact_2_values, source_fact_5_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.issue_filings_row_security_stamp() from public;
update public.issue_facts t set root_key = t.root_key
where t.target_project_keys is not null and (nullif(t.root_key, '') is not null and not (exists (select from public.issues p where p.key = t.root_key)));
update public.issue_filings t set root_key = t.root_key
where t.target_project_keys is not null and (nullif(t.filer_issue, '') is not null and not (exists (select from public.issues p where p.key = t.filer_issue)) or nullif(t.root_key, '') is not null and not (exists (select from public.issues p where p.key = t.root_key)));
