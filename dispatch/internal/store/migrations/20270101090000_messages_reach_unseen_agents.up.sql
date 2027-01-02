-- A message to an agent that its writer may not see reaches the agent. Where the writer's credential gives the message a
-- project, its readers read it, as before. Where it gives none, the message had its writer as its only reader. It names the
-- agent and the readers of the agent's project besides now, or the agent's one user where it has no project, and a reader
-- brings both names. What the writer learns stays the same: the message's keys are in no answer.
--
-- No row has to be stamped again. Only a writer who may not see every agent leaves such a message, and there is none
-- before a project is private or a person is limited.
create or replace function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$ select array_remove(array['person:' || public.dispatch_viewer_person(), 'conversation:session:' || public.dispatch_viewer_session()], null)
    || array(select 'conversation:project:' || project from unnest((select public.dispatch_viewer_projects())) project) $$;
create or replace function public.messages_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.messages%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; recipient_awaited boolean := false;
source_scan boolean;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_4_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.issue_key is distinct from old.issue_key or new.target is distinct from old.target or new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_every_project := coalesce((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-outbox'), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('*' = any(old.target_project_keys)) and not marked_every_project; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
if tg_op = 'INSERT' or (new.target is distinct from old.target) then
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys((t.target)::text, true) named;
  if new.recipient_decided = 'unseen' then
    select named.recipient_project, named.recipient_person into new.recipient_project, new.recipient_person from public.dispatch_recipient_keys((t.target)::text, false) named;
  end if;
elsif old.recipient_decided is not null then
  new.recipient_project := old.recipient_project;
  new.recipient_person := old.recipient_person;
  new.recipient_decided := old.recipient_decided;
else
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys((t.target)::text, false) named;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (t.target)::text, t.recipient_decided is not null, case when t.recipient_decided is distinct from 'unseen' then t.recipient_project end, case when t.recipient_decided is distinct from 'unseen' then t.recipient_person end, t.writer_origin);
  awaited := recorded_writer.awaited or recorded_writer.project_key is null and recipient_awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
end if;
t := new;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_0_present, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.author is distinct from old.author or new.body is distinct from old.body) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.author ->> 'kind' = 'system') and (t.author ->> 'id' = 'dispatch-reviewer') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.author is distinct from old.author or new.body is distinct from old.body) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), array(select (p.project_key)::text from source_rows p) into source_1_present, source_fact_2_exists, source_fact_7_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if ((t.replies_to_quote is not null or t.replies_to_block is not null)) and (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  select true, coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), array(select (p.project_key)::text), array(select (unnest(p.target_project_keys))::text), coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_exists, source_fact_1_exists, source_fact_5_values, source_fact_6_values, source_fact_8_required, source_fact_8_parties, source_fact_9_required, source_fact_9_parties from public.messages p where (p.id = t.in_reply_to);
  if not found then source_2_present := false; source_fact_0_exists := false; source_fact_1_exists := false; source_fact_5_values := '{}'::text[]; source_fact_6_values := '{}'::text[]; source_fact_8_required := false; source_fact_8_parties := '{}'::text[]; source_fact_9_required := false; source_fact_9_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to)) then
if (t.in_reply_to) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.in_reply_to is distinct from old.in_reply_to) then
    perform 1 from public.messages p where (p.id = t.in_reply_to) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.parties))::text where p.project_key is null) into source_3_present, source_fact_4_values from public.messages p where (p.id = t.in_reply_to);
  if not found then source_3_present := false; source_fact_4_values := '{}'::text[]; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person union all select unnest(array['conversation:session:' || substring(t.target from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person union all select unnest(array['conversation:session:' || substring(t.target from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_4_values) as person union all select unnest(array['conversation:session:' || substring(t.target from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present)))) and not (exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.issue_key is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties, (case when source_fact_3_project is null and source_fact_3_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_3_project is null and source_fact_3_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_3_present union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_0_present union all select 3 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'messages' then
  if not exists (select from public.key_fills fill where fill.table_name = 'messages' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    new.recipient_project := null;
    new.recipient_person := null;
    new.recipient_decided := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.messages_row_security_stamp() from public;
