CREATE OR REPLACE FUNCTION public.branch_commits_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.branch_commits%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_check_map_heads_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_check_map_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_check_maps_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_check_maps%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_check_runs_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_check_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_check_suites_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_check_suites%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_commit_statuses_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_commit_statuses%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_merged_head_runs_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_merged_head_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo)) then
if (t.pull_request) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo)) then
if (t.pull_request) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.pull_request) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.pull_request) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo)) then
if (t.pull_request) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pull_request is distinct from old.pull_request or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.pull_request) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pull_request)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pull_request)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_workflow_jobs_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_workflow_jobs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.ci_workflow_runs_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.ci_workflow_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.commit_holds_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.commit_holds%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_12_required boolean := false; source_fact_12_parties text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_42_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_13_required boolean := false; source_fact_13_parties text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_43_exists boolean := false;
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_45_exists boolean := false;
source_3_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_46_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_44_exists boolean := false;
source_5_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_47_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_6_exists, source_fact_12_required, source_fact_12_parties, source_fact_18_exists, source_fact_24_exists, source_fact_30_exists, source_fact_36_exists, source_fact_42_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_7_exists, source_fact_13_required, source_fact_13_parties, source_fact_19_exists, source_fact_25_exists, source_fact_31_exists, source_fact_37_exists, source_fact_43_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.merge_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.merge_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.merge_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.merge_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_3_values, source_fact_9_exists, source_fact_15_required, source_fact_15_parties, source_fact_21_exists, source_fact_27_exists, source_fact_33_exists, source_fact_39_exists, source_fact_45_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.merge_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.merge_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.merge_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.merge_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.merge_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.merge_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_4_values, source_fact_10_exists, source_fact_16_required, source_fact_16_parties, source_fact_22_exists, source_fact_28_exists, source_fact_34_exists, source_fact_40_exists, source_fact_46_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_2_values, source_fact_8_exists, source_fact_14_required, source_fact_14_parties, source_fact_20_exists, source_fact_26_exists, source_fact_32_exists, source_fact_38_exists, source_fact_44_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo)) then
if (t.merge_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.merge_sha is distinct from old.merge_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.merge_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.merge_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_5_values, source_fact_11_exists, source_fact_17_required, source_fact_17_parties, source_fact_23_exists, source_fact_29_exists, source_fact_35_exists, source_fact_41_exists, source_fact_47_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) then null::boolean else not (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists or source_fact_28_exists or source_fact_29_exists) end as key_source_rule_required, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists) then null::boolean else (source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.commit_pull_reads_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.commit_pull_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.delivery_changes_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.delivery_changes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_1_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_2_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_12_required boolean := false; source_fact_12_parties text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_32_exists boolean := false;
source_3_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_34_exists boolean := false;
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_13_required boolean := false; source_fact_13_parties text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_33_exists boolean := false;
source_5_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_35_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.repo) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.repo) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_5_values, source_fact_11_exists;
end if;
end if;
if true then
if (t.kind in ('issue_facts', 'issue_filings')) and (t.ref) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.ref) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_4_values, source_fact_10_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind = 'pull_request') and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_0_values, source_fact_6_exists, source_fact_12_required, source_fact_12_parties, source_fact_16_exists, source_fact_20_exists, source_fact_24_exists, source_fact_28_exists, source_fact_32_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind = 'pull_request') and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_2_values, source_fact_8_exists, source_fact_14_required, source_fact_14_parties, source_fact_18_exists, source_fact_22_exists, source_fact_26_exists, source_fact_30_exists, source_fact_34_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind = 'pull_request') and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number::text = t.ref) and (p.number = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_1_values, source_fact_7_exists, source_fact_13_required, source_fact_13_parties, source_fact_17_exists, source_fact_21_exists, source_fact_25_exists, source_fact_29_exists, source_fact_33_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo)) then
if (t.kind in ('run', 'run_job')) and (t.repo) is not null and (t.ref) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.ref is distinct from old.ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_runs p where (p.repo = t.repo) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_runs p where (p.repo = t.repo) and (p.run_id::text = t.ref) and (p.run_id = (case when (t.ref) ~ '^-?[0-9]{1,18}$' then (t.ref)::bigint end)) order by p.repo, p.run_id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_3_values, source_fact_9_exists, source_fact_15_required, source_fact_15_parties, source_fact_19_exists, source_fact_23_exists, source_fact_27_exists, source_fact_31_exists, source_fact_35_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists) then null::boolean else not (source_fact_16_exists or source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or exists (select from jsonb_array_elements(case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists) then null::boolean else (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) or exists (select from jsonb_array_elements(case when t.kind = 'pull_request' and t.ref ~ '^[0-9]{1,9}$' then jsonb_build_array(t.ref::integer) else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.delivery_runs_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.delivery_runs%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_12_required boolean := false; source_fact_12_parties text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_42_exists boolean := false;
source_1_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_45_exists boolean := false;
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_46_exists boolean := false;
source_3_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_44_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_47_exists boolean := false;
source_5_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_13_required boolean := false; source_fact_13_parties text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_43_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_6_exists, source_fact_12_required, source_fact_12_parties, source_fact_18_exists, source_fact_24_exists, source_fact_30_exists, source_fact_36_exists, source_fact_42_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number is null) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_3_values, source_fact_9_exists, source_fact_15_required, source_fact_15_parties, source_fact_21_exists, source_fact_27_exists, source_fact_33_exists, source_fact_39_exists, source_fact_45_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number is null) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_4_values, source_fact_10_exists, source_fact_16_required, source_fact_16_parties, source_fact_22_exists, source_fact_28_exists, source_fact_34_exists, source_fact_40_exists, source_fact_46_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.pr_number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.pr_number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_2_values, source_fact_8_exists, source_fact_14_required, source_fact_14_parties, source_fact_20_exists, source_fact_26_exists, source_fact_32_exists, source_fact_38_exists, source_fact_44_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number is null) and (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_5_values, source_fact_11_exists, source_fact_17_required, source_fact_17_parties, source_fact_23_exists, source_fact_29_exists, source_fact_35_exists, source_fact_41_exists, source_fact_47_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo)) then
if (t.pr_number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.pr_number is distinct from old.pr_number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.pr_number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_1_values, source_fact_7_exists, source_fact_13_required, source_fact_13_parties, source_fact_19_exists, source_fact_25_exists, source_fact_31_exists, source_fact_37_exists, source_fact_43_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) then null::boolean else not (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists or source_fact_28_exists or source_fact_29_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pr_number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists) then null::boolean else (source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.pr_number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.deploys_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.deploys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.commit_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.commit_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.commit_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo)) then
if (t.commit_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.commit_sha is distinct from old.commit_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.commit_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.events_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_generic_plan'
AS $function$
declare
  t public.events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_52_exists boolean := false;
source_fact_141_present boolean := false; source_fact_141_project text; source_fact_141_owner text; source_fact_141_parties text[];
source_1_present boolean := false;
source_fact_50_exists boolean := false;
source_fact_139_present boolean := false; source_fact_139_project text; source_fact_139_owner text; source_fact_139_parties text[];
source_2_present boolean := false;
source_fact_51_exists boolean := false;
source_fact_140_present boolean := false; source_fact_140_project text; source_fact_140_owner text; source_fact_140_parties text[];
source_3_present boolean := false;
source_fact_53_exists boolean := false;
source_fact_142_present boolean := false; source_fact_142_project text; source_fact_142_owner text; source_fact_142_parties text[];
source_4_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_59_exists boolean := false;
source_fact_60_required boolean := false; source_fact_60_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_55_exists boolean := false;
source_fact_144_present boolean := false; source_fact_144_project text; source_fact_144_owner text; source_fact_144_parties text[];
source_6_present boolean := false;
source_fact_54_exists boolean := false;
source_fact_143_present boolean := false; source_fact_143_project text; source_fact_143_owner text; source_fact_143_parties text[];
source_7_present boolean := false;
source_fact_47_exists boolean := false;
source_fact_136_present boolean := false; source_fact_136_project text; source_fact_136_owner text; source_fact_136_parties text[];
source_8_present boolean := false;
source_fact_48_exists boolean := false;
source_fact_137_present boolean := false; source_fact_137_project text; source_fact_137_owner text; source_fact_137_parties text[];
source_9_present boolean := false;
source_fact_49_exists boolean := false;
source_fact_138_present boolean := false; source_fact_138_project text; source_fact_138_owner text; source_fact_138_parties text[];
source_fact_145_values text[] := '{}'::text[];
source_fact_150_required boolean := false; source_fact_150_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_58_exists boolean := false;
source_fact_148_values text[] := '{}'::text[];
source_fact_149_values text[] := '{}'::text[];
source_fact_153_required boolean := false; source_fact_153_parties text[] := '{}'::text[];
source_fact_154_required boolean := false; source_fact_154_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_56_exists boolean := false;
source_fact_146_values text[] := '{}'::text[];
source_fact_151_required boolean := false; source_fact_151_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_57_exists boolean := false;
source_fact_147_values text[] := '{}'::text[];
source_fact_152_required boolean := false; source_fact_152_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_19_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_64_required boolean := false; source_fact_64_parties text[] := '{}'::text[];
source_fact_79_exists boolean := false;
source_fact_94_exists boolean := false;
source_fact_109_exists boolean := false;
source_fact_124_exists boolean := false;
source_14_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_22_values text[] := '{}'::text[];
source_fact_38_exists boolean := false;
source_fact_67_required boolean := false; source_fact_67_parties text[] := '{}'::text[];
source_fact_82_exists boolean := false;
source_fact_97_exists boolean := false;
source_fact_112_exists boolean := false;
source_fact_127_exists boolean := false;
source_15_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_25_values text[] := '{}'::text[];
source_fact_41_exists boolean := false;
source_fact_70_required boolean := false; source_fact_70_parties text[] := '{}'::text[];
source_fact_85_exists boolean := false;
source_fact_100_exists boolean := false;
source_fact_115_exists boolean := false;
source_fact_130_exists boolean := false;
source_16_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_28_values text[] := '{}'::text[];
source_fact_44_exists boolean := false;
source_fact_73_required boolean := false; source_fact_73_parties text[] := '{}'::text[];
source_fact_88_exists boolean := false;
source_fact_103_exists boolean := false;
source_fact_118_exists boolean := false;
source_fact_133_exists boolean := false;
source_17_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_21_values text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_66_required boolean := false; source_fact_66_parties text[] := '{}'::text[];
source_fact_81_exists boolean := false;
source_fact_96_exists boolean := false;
source_fact_111_exists boolean := false;
source_fact_126_exists boolean := false;
source_18_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_24_values text[] := '{}'::text[];
source_fact_40_exists boolean := false;
source_fact_69_required boolean := false; source_fact_69_parties text[] := '{}'::text[];
source_fact_84_exists boolean := false;
source_fact_99_exists boolean := false;
source_fact_114_exists boolean := false;
source_fact_129_exists boolean := false;
source_19_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_27_values text[] := '{}'::text[];
source_fact_43_exists boolean := false;
source_fact_72_required boolean := false; source_fact_72_parties text[] := '{}'::text[];
source_fact_87_exists boolean := false;
source_fact_102_exists boolean := false;
source_fact_117_exists boolean := false;
source_fact_132_exists boolean := false;
source_20_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_30_values text[] := '{}'::text[];
source_fact_46_exists boolean := false;
source_fact_75_required boolean := false; source_fact_75_parties text[] := '{}'::text[];
source_fact_90_exists boolean := false;
source_fact_105_exists boolean := false;
source_fact_120_exists boolean := false;
source_fact_135_exists boolean := false;
source_21_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_20_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_65_required boolean := false; source_fact_65_parties text[] := '{}'::text[];
source_fact_80_exists boolean := false;
source_fact_95_exists boolean := false;
source_fact_110_exists boolean := false;
source_fact_125_exists boolean := false;
source_22_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_23_values text[] := '{}'::text[];
source_fact_39_exists boolean := false;
source_fact_68_required boolean := false; source_fact_68_parties text[] := '{}'::text[];
source_fact_83_exists boolean := false;
source_fact_98_exists boolean := false;
source_fact_113_exists boolean := false;
source_fact_128_exists boolean := false;
source_23_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_26_values text[] := '{}'::text[];
source_fact_42_exists boolean := false;
source_fact_71_required boolean := false; source_fact_71_parties text[] := '{}'::text[];
source_fact_86_exists boolean := false;
source_fact_101_exists boolean := false;
source_fact_116_exists boolean := false;
source_fact_131_exists boolean := false;
source_24_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_29_values text[] := '{}'::text[];
source_fact_45_exists boolean := false;
source_fact_74_required boolean := false; source_fact_74_parties text[] := '{}'::text[];
source_fact_89_exists boolean := false;
source_fact_104_exists boolean := false;
source_fact_119_exists boolean := false;
source_fact_134_exists boolean := false;
source_25_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_18_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_63_required boolean := false; source_fact_63_parties text[] := '{}'::text[];
source_fact_78_exists boolean := false;
source_fact_93_exists boolean := false;
source_fact_108_exists boolean := false;
source_fact_123_exists boolean := false;
source_26_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_61_required boolean := false; source_fact_61_parties text[] := '{}'::text[];
source_fact_76_exists boolean := false;
source_fact_91_exists boolean := false;
source_fact_106_exists boolean := false;
source_fact_121_exists boolean := false;
source_27_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_17_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_62_required boolean := false; source_fact_62_parties text[] := '{}'::text[];
source_fact_77_exists boolean := false;
source_fact_92_exists boolean := false;
source_fact_107_exists boolean := false;
source_fact_122_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := ((old.subject_project is null and old.owner is null) or old.target_project_keys is null) or old.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') and (old.source_rule_required is null or old.words_unread is null); end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) and (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) then
  perform 1 from public.agent_sessions named where named.id = (t.payload ->> 'session_id') for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext((t.payload ->> 'session_id')));
  end if;
end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.actor)->>'project';
    new.writer_person := case when (t.actor)->>'kind' = 'user' then (t.actor)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_141.present, false), source_home_141.project, source_home_141.owner, source_home_141.parties into source_0_present, source_fact_52_exists, source_fact_141_present, source_fact_141_project, source_fact_141_owner, source_fact_141_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_141 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('child.added', 'child.status', 'child.removed')) and (t.payload ->> 'child_key') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_139.present, false), source_home_139.project, source_home_139.owner, source_home_139.parties into source_1_present, source_fact_50_exists, source_fact_139_present, source_fact_139_project, source_fact_139_owner, source_fact_139_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_139 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('step.recorded', 'plan.recorded')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_140.present, false), source_home_140.project, source_home_140.owner, source_home_140.parties into source_2_present, source_fact_51_exists, source_fact_140_present, source_fact_140_project, source_fact_140_owner, source_fact_140_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_140 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_142.present, false), source_home_142.project, source_home_142.owner, source_home_142.parties into source_3_present, source_fact_53_exists, source_fact_142_present, source_fact_142_project, source_fact_142_owner, source_fact_142_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_142 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') and ((t.payload ->> 'session_id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_15_values, source_fact_31_exists, source_fact_59_exists, source_fact_60_required, source_fact_60_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'references.published') and (t.payload ->> 'artifact_id') is not null and (t.payload ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_144.present, false), source_home_144.project, source_home_144.owner, source_home_144.parties into source_5_present, source_fact_55_exists, source_fact_144_present, source_fact_144_project, source_fact_144_owner, source_fact_144_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_144 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_143.present, false), source_home_143.project, source_home_143.owner, source_home_143.parties into source_6_present, source_fact_54_exists, source_fact_143_present, source_fact_143_project, source_fact_143_owner, source_fact_143_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_143 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'ask.%') and (coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_136.present, false), source_home_136.project, source_home_136.owner, source_home_136.parties into source_7_present, source_fact_47_exists, source_fact_136_present, source_fact_136_project, source_fact_136_owner, source_fact_136_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_136 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'comment.%') and (coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_137.present, false), source_home_137.project, source_home_137.owner, source_home_137.parties into source_8_present, source_fact_48_exists, source_fact_137_present, source_fact_137_project, source_fact_137_owner, source_fact_137_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_137 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'message.%') and (coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_138.present, false), source_home_138.project, source_home_138.owner, source_home_138.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_49_exists, source_fact_138_present, source_fact_138_project, source_fact_138_owner, source_fact_138_parties, source_fact_145_values, source_fact_150_required, source_fact_150_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_138 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_58_exists, source_fact_148_values, source_fact_149_values, source_fact_153_required, source_fact_153_parties, source_fact_154_required, source_fact_154_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.type = 'role.undelivered') and not source_10_present then
  raise exception 'the named parent of events is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'message.delivery') and (t.payload ->> 'message_id') is not null and (t.payload ->> 'attempt') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.message_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_56_exists, source_fact_146_values, source_fact_151_required, source_fact_151_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'comment.delivery') and (t.payload ->> 'comment_id') is not null and (t.payload ->> 'attempt') is not null and (t.payload ->> 'target') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_57_exists, source_fact_147_values, source_fact_152_required, source_fact_152_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.deployed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_13_present, source_fact_3_exists, source_fact_19_values, source_fact_35_exists, source_fact_64_required, source_fact_64_parties, source_fact_79_exists, source_fact_94_exists, source_fact_109_exists, source_fact_124_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_attribution_changed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_14_present, source_fact_6_exists, source_fact_22_values, source_fact_38_exists, source_fact_67_required, source_fact_67_parties, source_fact_82_exists, source_fact_97_exists, source_fact_112_exists, source_fact_127_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_closed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_15_present, source_fact_9_exists, source_fact_25_values, source_fact_41_exists, source_fact_70_required, source_fact_70_parties, source_fact_85_exists, source_fact_100_exists, source_fact_115_exists, source_fact_130_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'merge_window.stack_lending_changed') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_16_present, source_fact_12_exists, source_fact_28_values, source_fact_44_exists, source_fact_73_required, source_fact_73_parties, source_fact_88_exists, source_fact_103_exists, source_fact_118_exists, source_fact_133_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.deployed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_17_present, source_fact_5_exists, source_fact_21_values, source_fact_37_exists, source_fact_66_required, source_fact_66_parties, source_fact_81_exists, source_fact_96_exists, source_fact_111_exists, source_fact_126_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_attribution_changed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_18_present, source_fact_8_exists, source_fact_24_values, source_fact_40_exists, source_fact_69_required, source_fact_69_parties, source_fact_84_exists, source_fact_99_exists, source_fact_114_exists, source_fact_129_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_closed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (p.repo = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_19_present, source_fact_11_exists, source_fact_27_values, source_fact_43_exists, source_fact_72_required, source_fact_72_parties, source_fact_87_exists, source_fact_102_exists, source_fact_117_exists, source_fact_132_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'merge_window.stack_lending_changed') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_20_present, source_fact_14_exists, source_fact_30_values, source_fact_46_exists, source_fact_75_required, source_fact_75_parties, source_fact_90_exists, source_fact_105_exists, source_fact_120_exists, source_fact_135_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.deployed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_21_present, source_fact_4_exists, source_fact_20_values, source_fact_36_exists, source_fact_65_required, source_fact_65_parties, source_fact_80_exists, source_fact_95_exists, source_fact_110_exists, source_fact_125_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_attribution_changed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_22_present, source_fact_7_exists, source_fact_23_values, source_fact_39_exists, source_fact_68_required, source_fact_68_parties, source_fact_83_exists, source_fact_98_exists, source_fact_113_exists, source_fact_128_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'issue.pull_request_closed') and (t.payload ->> 'number') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number::text = t.payload ->> 'number') and (p.number = (case when (t.payload ->> 'number') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'number')::bigint end)) and (lower(p.repo) = lower(t.payload ->> 'repo')) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_23_present, source_fact_10_exists, source_fact_26_values, source_fact_42_exists, source_fact_71_required, source_fact_71_parties, source_fact_86_exists, source_fact_101_exists, source_fact_116_exists, source_fact_131_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'merge_window.stack_lending_changed') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_24_present, source_fact_13_exists, source_fact_29_values, source_fact_45_exists, source_fact_74_required, source_fact_74_parties, source_fact_89_exists, source_fact_104_exists, source_fact_119_exists, source_fact_134_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'merge_bot.group_recorded') and (t.payload ->> 'repo') is not null and (t.payload ->> 'group') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.merge_bot_groups p where (p.repo = t.payload ->> 'repo') and (p.id::text = t.payload ->> 'group') and (p.id = (case when (t.payload ->> 'group') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'group')::uuid end)) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_groups p where (p.repo = t.payload ->> 'repo') and (p.id::text = t.payload ->> 'group') and (p.id = (case when (t.payload ->> 'group') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'group')::uuid end)) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_25_present, source_fact_2_exists, source_fact_18_values, source_fact_34_exists, source_fact_63_required, source_fact_63_parties, source_fact_78_exists, source_fact_93_exists, source_fact_108_exists, source_fact_123_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'deploy.written') and (t.payload ->> 'id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.deploys p where (p.id::text = t.payload ->> 'id') and (p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.deploys p where (p.id::text = t.payload ->> 'id') and (p.id = (case when (t.payload ->> 'id') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_26_present, source_fact_0_exists, source_fact_16_values, source_fact_32_exists, source_fact_61_required, source_fact_61_parties, source_fact_76_exists, source_fact_91_exists, source_fact_106_exists, source_fact_121_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'deploy.recorded') and (t.payload ->> 'program') is not null and (t.payload ->> 'commit') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.deploys p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.program = t.payload ->> 'program') and (p.commit_sha = t.payload ->> 'commit') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.deploys p where (lower(p.repo) = lower(t.payload ->> 'repo')) and (p.program = t.payload ->> 'program') and (p.commit_sha = t.payload ->> 'commit') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_27_present, source_fact_1_exists, source_fact_17_values, source_fact_33_exists, source_fact_62_required, source_fact_62_parties, source_fact_77_exists, source_fact_92_exists, source_fact_107_exists, source_fact_122_exists;
end if;
end if;
copy_pending := ('*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_145_values) as project union all select unnest(source_fact_145_values) as project union all select unnest(source_fact_146_values) as project union all select unnest(source_fact_147_values) as project union all select unnest(source_fact_148_values) as project union all select unnest(source_fact_149_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_47_exists and not source_fact_48_exists and not source_fact_49_exists and not source_fact_50_exists and not source_fact_51_exists and not source_fact_52_exists and not source_fact_53_exists and not source_fact_54_exists and not source_fact_55_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_56_exists and not source_fact_57_exists and not source_fact_58_exists and not source_fact_58_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists and not source_fact_42_exists and not source_fact_43_exists and not source_fact_44_exists and not source_fact_45_exists and not source_fact_46_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_47_exists and not source_fact_48_exists and not source_fact_49_exists and not source_fact_50_exists and not source_fact_51_exists and not source_fact_52_exists and not source_fact_53_exists and not source_fact_54_exists and not source_fact_55_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_56_exists and not source_fact_57_exists and not source_fact_58_exists and not source_fact_58_exists))) and not (exists (select from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_106_exists or source_fact_107_exists or source_fact_108_exists or source_fact_109_exists or source_fact_110_exists or source_fact_111_exists or source_fact_112_exists or source_fact_113_exists or source_fact_114_exists or source_fact_115_exists or source_fact_116_exists or source_fact_117_exists or source_fact_118_exists or source_fact_119_exists or source_fact_120_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or (source_fact_76_exists or source_fact_77_exists or source_fact_78_exists or source_fact_79_exists or source_fact_80_exists or source_fact_81_exists or source_fact_82_exists or source_fact_83_exists or source_fact_84_exists or source_fact_85_exists or source_fact_86_exists or source_fact_87_exists or source_fact_88_exists or source_fact_89_exists or source_fact_90_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_121_exists or source_fact_122_exists or source_fact_123_exists or source_fact_124_exists or source_fact_125_exists or source_fact_126_exists or source_fact_127_exists or source_fact_128_exists or source_fact_129_exists or source_fact_130_exists or source_fact_131_exists or source_fact_132_exists or source_fact_133_exists or source_fact_134_exists or source_fact_135_exists) then null::boolean else (source_fact_91_exists or source_fact_92_exists or source_fact_93_exists or source_fact_94_exists or source_fact_95_exists or source_fact_96_exists or source_fact_97_exists or source_fact_98_exists or source_fact_99_exists or source_fact_100_exists or source_fact_101_exists or source_fact_102_exists or source_fact_103_exists or source_fact_104_exists or source_fact_105_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists or (t.type = 'merge_bot.group_recorded') and not source_fact_2_exists end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_136_project)::text as project, (source_fact_136_owner)::text as owner, (source_fact_136_parties)::text[] as parties, (case when source_fact_136_project is null and source_fact_136_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_136_project is null and source_fact_136_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_136_present union all select 1 as place, (source_fact_137_project)::text as project, (source_fact_137_owner)::text as owner, (source_fact_137_parties)::text[] as parties, (case when source_fact_137_project is null and source_fact_137_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_137_project is null and source_fact_137_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_137_present union all select 2 as place, (source_fact_138_project)::text as project, (source_fact_138_owner)::text as owner, (source_fact_138_parties)::text[] as parties, (case when source_fact_138_project is null and source_fact_138_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_138_project is null and source_fact_138_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_138_present union all select 3 as place, (source_fact_139_project)::text as project, (source_fact_139_owner)::text as owner, (source_fact_139_parties)::text[] as parties, (case when source_fact_139_project is null and source_fact_139_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_139_project is null and source_fact_139_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_139_present union all select 4 as place, (source_fact_140_project)::text as project, (source_fact_140_owner)::text as owner, (source_fact_140_parties)::text[] as parties, (case when source_fact_140_project is null and source_fact_140_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_140_project is null and source_fact_140_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_140_present union all select 5 as place, (source_fact_141_project)::text as project, (source_fact_141_owner)::text as owner, (source_fact_141_parties)::text[] as parties, (case when source_fact_141_project is null and source_fact_141_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_141_project is null and source_fact_141_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_141_present union all select 6 as place, (source_fact_142_project)::text as project, (source_fact_142_owner)::text as owner, (source_fact_142_parties)::text[] as parties, (case when source_fact_142_project is null and source_fact_142_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_142_project is null and source_fact_142_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_142_present union all select 7 as place, (source_fact_143_project)::text as project, (source_fact_143_owner)::text as owner, (source_fact_143_parties)::text[] as parties, (case when source_fact_143_project is null and source_fact_143_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_143_project is null and source_fact_143_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_143_present union all select 8 as place, (source_fact_144_project)::text as project, (source_fact_144_owner)::text as owner, (source_fact_144_parties)::text[] as parties, (case when source_fact_144_project is null and source_fact_144_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_144_project is null and source_fact_144_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_144_present union all select 9 as place, (source_fact_138_project)::text as project, (source_fact_138_owner)::text as owner, (source_fact_138_parties)::text[] as parties, (case when source_fact_138_project is null and source_fact_138_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_138_project is null and source_fact_138_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_138_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists and not source_fact_42_exists and not source_fact_43_exists and not source_fact_44_exists and not source_fact_45_exists and not source_fact_46_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_47_exists and not source_fact_48_exists and not source_fact_49_exists and not source_fact_50_exists and not source_fact_51_exists and not source_fact_52_exists and not source_fact_53_exists and not source_fact_54_exists and not source_fact_55_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_56_exists and not source_fact_57_exists and not source_fact_58_exists and not source_fact_58_exists))) and not (exists (select from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_145_values) as project union all select unnest(source_fact_145_values) as project union all select unnest(source_fact_146_values) as project union all select unnest(source_fact_147_values) as project union all select unnest(source_fact_148_values) as project union all select unnest(source_fact_149_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_145_values) as project union all select unnest(source_fact_145_values) as project union all select unnest(source_fact_146_values) as project union all select unnest(source_fact_147_values) as project union all select unnest(source_fact_148_values) as project union all select unnest(source_fact_149_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_150_parties as parties where source_fact_150_required union all select source_fact_151_parties as parties where source_fact_151_required union all select source_fact_152_parties as parties where source_fact_152_required union all select source_fact_153_parties as parties where source_fact_153_required union all select source_fact_154_parties as parties where source_fact_154_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_106_exists or source_fact_107_exists or source_fact_108_exists or source_fact_109_exists or source_fact_110_exists or source_fact_111_exists or source_fact_112_exists or source_fact_113_exists or source_fact_114_exists or source_fact_115_exists or source_fact_116_exists or source_fact_117_exists or source_fact_118_exists or source_fact_119_exists or source_fact_120_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or (source_fact_76_exists or source_fact_77_exists or source_fact_78_exists or source_fact_79_exists or source_fact_80_exists or source_fact_81_exists or source_fact_82_exists or source_fact_83_exists or source_fact_84_exists or source_fact_85_exists or source_fact_86_exists or source_fact_87_exists or source_fact_88_exists or source_fact_89_exists or source_fact_90_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_121_exists or source_fact_122_exists or source_fact_123_exists or source_fact_124_exists or source_fact_125_exists or source_fact_126_exists or source_fact_127_exists or source_fact_128_exists or source_fact_129_exists or source_fact_130_exists or source_fact_131_exists or source_fact_132_exists or source_fact_133_exists or source_fact_134_exists or source_fact_135_exists) then null::boolean else (source_fact_91_exists or source_fact_92_exists or source_fact_93_exists or source_fact_94_exists or source_fact_95_exists or source_fact_96_exists or source_fact_97_exists or source_fact_98_exists or source_fact_99_exists or source_fact_100_exists or source_fact_101_exists or source_fact_102_exists or source_fact_103_exists or source_fact_104_exists or source_fact_105_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists or (t.type = 'merge_bot.group_recorded') and not source_fact_2_exists end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_136_project)::text as project, (source_fact_136_owner)::text as owner, (source_fact_136_parties)::text[] as parties, (case when source_fact_136_project is null and source_fact_136_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_136_project is null and source_fact_136_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_136_present union all select 1 as place, (source_fact_137_project)::text as project, (source_fact_137_owner)::text as owner, (source_fact_137_parties)::text[] as parties, (case when source_fact_137_project is null and source_fact_137_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_137_project is null and source_fact_137_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_137_present union all select 2 as place, (source_fact_138_project)::text as project, (source_fact_138_owner)::text as owner, (source_fact_138_parties)::text[] as parties, (case when source_fact_138_project is null and source_fact_138_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_138_project is null and source_fact_138_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_138_present union all select 3 as place, (source_fact_139_project)::text as project, (source_fact_139_owner)::text as owner, (source_fact_139_parties)::text[] as parties, (case when source_fact_139_project is null and source_fact_139_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_139_project is null and source_fact_139_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_139_present union all select 4 as place, (source_fact_140_project)::text as project, (source_fact_140_owner)::text as owner, (source_fact_140_parties)::text[] as parties, (case when source_fact_140_project is null and source_fact_140_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_140_project is null and source_fact_140_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_140_present union all select 5 as place, (source_fact_141_project)::text as project, (source_fact_141_owner)::text as owner, (source_fact_141_parties)::text[] as parties, (case when source_fact_141_project is null and source_fact_141_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_141_project is null and source_fact_141_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_141_present union all select 6 as place, (source_fact_142_project)::text as project, (source_fact_142_owner)::text as owner, (source_fact_142_parties)::text[] as parties, (case when source_fact_142_project is null and source_fact_142_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_142_project is null and source_fact_142_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_142_present union all select 7 as place, (source_fact_143_project)::text as project, (source_fact_143_owner)::text as owner, (source_fact_143_parties)::text[] as parties, (case when source_fact_143_project is null and source_fact_143_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_143_project is null and source_fact_143_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_143_present union all select 8 as place, (source_fact_144_project)::text as project, (source_fact_144_owner)::text as owner, (source_fact_144_parties)::text[] as parties, (case when source_fact_144_project is null and source_fact_144_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_144_project is null and source_fact_144_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_144_present union all select 9 as place, (source_fact_138_project)::text as project, (source_fact_138_owner)::text as owner, (source_fact_138_parties)::text[] as parties, (case when source_fact_138_project is null and source_fact_138_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_138_project is null and source_fact_138_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_138_present union all select 10 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
t.target_project_keys := old.target_project_keys;
t.target_owner_required := old.target_owner_required;
t.target_parties := old.target_parties;
t.source_rule_required := old.source_rule_required;
t.words_unread := old.words_unread;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) then t.target_project_keys else case when (not (not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_37_exists and not source_fact_38_exists and not source_fact_39_exists and not source_fact_40_exists and not source_fact_41_exists and not source_fact_42_exists and not source_fact_43_exists and not source_fact_44_exists and not source_fact_45_exists and not source_fact_46_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_47_exists and not source_fact_48_exists and not source_fact_49_exists and not source_fact_50_exists and not source_fact_51_exists and not source_fact_52_exists and not source_fact_53_exists and not source_fact_54_exists and not source_fact_55_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_49_exists and not source_fact_56_exists and not source_fact_57_exists and not source_fact_58_exists and not source_fact_58_exists))) and not (exists (select from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project union all select unnest(source_fact_24_values) as project union all select unnest(source_fact_25_values) as project union all select unnest(source_fact_26_values) as project union all select unnest(source_fact_27_values) as project union all select unnest(source_fact_28_values) as project union all select unnest(source_fact_29_values) as project union all select unnest(source_fact_30_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end end as key_target_project_keys, case when (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) then t.target_owner_required else exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) required) end as key_target_owner_required, case when (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) then t.target_parties else array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_59_exists union all select source_fact_60_parties as parties where source_fact_60_required union all select source_fact_61_parties as parties where source_fact_61_required union all select source_fact_62_parties as parties where source_fact_62_required union all select source_fact_63_parties as parties where source_fact_63_required union all select source_fact_64_parties as parties where source_fact_64_required union all select source_fact_65_parties as parties where source_fact_65_required union all select source_fact_66_parties as parties where source_fact_66_required union all select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) end as key_target_parties, case when (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) then t.source_rule_required else case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_106_exists or source_fact_107_exists or source_fact_108_exists or source_fact_109_exists or source_fact_110_exists or source_fact_111_exists or source_fact_112_exists or source_fact_113_exists or source_fact_114_exists or source_fact_115_exists or source_fact_116_exists or source_fact_117_exists or source_fact_118_exists or source_fact_119_exists or source_fact_120_exists) then null::boolean else not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or (source_fact_76_exists or source_fact_77_exists or source_fact_78_exists or source_fact_79_exists or source_fact_80_exists or source_fact_81_exists or source_fact_82_exists or source_fact_83_exists or source_fact_84_exists or source_fact_85_exists or source_fact_86_exists or source_fact_87_exists or source_fact_88_exists or source_fact_89_exists or source_fact_90_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end end as key_source_rule_required, case when (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) and t.source_rule_required is not null and t.words_unread is not null and not (source_fact_0_exists or source_fact_1_exists or source_fact_2_exists or source_fact_3_exists or source_fact_4_exists or source_fact_5_exists or source_fact_6_exists or source_fact_7_exists or source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) then t.words_unread else case when not (t.type in ('deploy.written', 'deploy.recorded', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')) or (source_fact_121_exists or source_fact_122_exists or source_fact_123_exists or source_fact_124_exists or source_fact_125_exists or source_fact_126_exists or source_fact_127_exists or source_fact_128_exists or source_fact_129_exists or source_fact_130_exists or source_fact_131_exists or source_fact_132_exists or source_fact_133_exists or source_fact_134_exists or source_fact_135_exists) then null::boolean else (source_fact_91_exists or source_fact_92_exists or source_fact_93_exists or source_fact_94_exists or source_fact_95_exists or source_fact_96_exists or source_fact_97_exists or source_fact_98_exists or source_fact_99_exists or source_fact_100_exists or source_fact_101_exists or source_fact_102_exists or source_fact_103_exists or source_fact_104_exists or source_fact_105_exists) or exists (select from jsonb_array_elements(case when t.type in ('issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then jsonb_build_array(t.payload -> 'number') when t.type = 'merge_window.stack_lending_changed' then jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender') else '[]'::jsonb end) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.payload ->> 'repo') and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) or (t.type = 'deploy.written') and not source_fact_0_exists or (t.type = 'deploy.recorded') and not source_fact_1_exists or (t.type = 'merge_bot.group_recorded') and not source_fact_2_exists end end as key_words_unread, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_groups_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_groups%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.left_out is distinct from old.left_out or new.members is distinct from old.members or new.repo is distinct from old.repo or new.verdicts is distinct from old.verdicts) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_merges_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_merges%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_29_exists boolean := false;
source_1_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_11_required boolean := false; source_fact_11_parties text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_31_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_30_exists boolean := false;
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_28_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties, source_fact_13_exists, source_fact_17_exists, source_fact_21_exists, source_fact_25_exists, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_3_values, source_fact_7_exists, source_fact_11_required, source_fact_11_parties, source_fact_15_exists, source_fact_19_exists, source_fact_23_exists, source_fact_27_exists, source_fact_31_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.layers is distinct from old.layers or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_6_exists, source_fact_10_required, source_fact_10_parties, source_fact_14_exists, source_fact_18_exists, source_fact_22_exists, source_fact_26_exists, source_fact_30_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties, source_fact_12_exists, source_fact_16_exists, source_fact_20_exists, source_fact_24_exists, source_fact_28_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select source_fact_11_parties as parties where source_fact_11_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) then null::boolean else not (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists) or (source_fact_16_exists or source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists) then null::boolean else (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_outcomes_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_outcomes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_pull_request_claims_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_pull_request_claims%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_25_exists boolean := false;
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_24_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if (t.body_issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.body_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_3_values, source_fact_7_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_6_exists, source_fact_10_required, source_fact_10_parties, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists, source_fact_24_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists) then null::boolean else not (source_fact_11_exists or source_fact_12_exists or source_fact_13_exists) or (source_fact_14_exists or source_fact_15_exists or source_fact_16_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_23_exists or source_fact_24_exists or source_fact_25_exists) then null::boolean else (source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_queue_reads_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_queue_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.entries is distinct from old.entries or new.groups is distinct from old.groups or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_run_causes_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_run_causes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_51_exists boolean := false;
source_fact_61_exists boolean := false;
source_fact_71_exists boolean := false;
source_1_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_54_exists boolean := false;
source_fact_64_exists boolean := false;
source_fact_74_exists boolean := false;
source_2_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_55_exists boolean := false;
source_fact_65_exists boolean := false;
source_fact_75_exists boolean := false;
source_3_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_27_required boolean := false; source_fact_27_parties text[] := '{}'::text[];
source_fact_37_exists boolean := false;
source_fact_47_exists boolean := false;
source_fact_57_exists boolean := false;
source_fact_67_exists boolean := false;
source_fact_77_exists boolean := false;
source_4_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_fact_38_exists boolean := false;
source_fact_48_exists boolean := false;
source_fact_58_exists boolean := false;
source_fact_68_exists boolean := false;
source_fact_78_exists boolean := false;
source_5_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_23_required boolean := false; source_fact_23_parties text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_53_exists boolean := false;
source_fact_63_exists boolean := false;
source_fact_73_exists boolean := false;
source_6_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_56_exists boolean := false;
source_fact_66_exists boolean := false;
source_fact_76_exists boolean := false;
source_7_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_39_exists boolean := false;
source_fact_49_exists boolean := false;
source_fact_59_exists boolean := false;
source_fact_69_exists boolean := false;
source_fact_79_exists boolean := false;
source_8_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_22_required boolean := false; source_fact_22_parties text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_52_exists boolean := false;
source_fact_62_exists boolean := false;
source_fact_72_exists boolean := false;
source_9_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_50_exists boolean := false;
source_fact_60_exists boolean := false;
source_fact_70_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_11_exists, source_fact_21_required, source_fact_21_parties, source_fact_31_exists, source_fact_41_exists, source_fact_51_exists, source_fact_61_exists, source_fact_71_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.group_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.group_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.group_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.group_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_4_values, source_fact_14_exists, source_fact_24_required, source_fact_24_parties, source_fact_34_exists, source_fact_44_exists, source_fact_54_exists, source_fact_64_exists, source_fact_74_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.group_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.group_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.group_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.group_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.group_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.group_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_5_values, source_fact_15_exists, source_fact_25_required, source_fact_25_parties, source_fact_35_exists, source_fact_45_exists, source_fact_55_exists, source_fact_65_exists, source_fact_75_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_7_values, source_fact_17_exists, source_fact_27_required, source_fact_27_parties, source_fact_37_exists, source_fact_47_exists, source_fact_57_exists, source_fact_67_exists, source_fact_77_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_8_values, source_fact_18_exists, source_fact_28_required, source_fact_28_parties, source_fact_38_exists, source_fact_48_exists, source_fact_58_exists, source_fact_68_exists, source_fact_78_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_3_values, source_fact_13_exists, source_fact_23_required, source_fact_23_parties, source_fact_33_exists, source_fact_43_exists, source_fact_53_exists, source_fact_63_exists, source_fact_73_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if (t.group_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.group_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.group_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_6_values, source_fact_16_exists, source_fact_26_required, source_fact_26_parties, source_fact_36_exists, source_fact_46_exists, source_fact_56_exists, source_fact_66_exists, source_fact_76_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_7_present, source_fact_9_values, source_fact_19_exists, source_fact_29_required, source_fact_29_parties, source_fact_39_exists, source_fact_49_exists, source_fact_59_exists, source_fact_69_exists, source_fact_79_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.named is distinct from old.named or new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_8_present, source_fact_2_values, source_fact_12_exists, source_fact_22_required, source_fact_22_parties, source_fact_32_exists, source_fact_42_exists, source_fact_52_exists, source_fact_62_exists, source_fact_72_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo)) then
if (t.repo) is not null and (t.group_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_sha is distinct from old.group_sha or new.repo is distinct from old.repo) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.sha = t.group_sha) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.sha = t.group_sha) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_9_present, source_fact_0_values, source_fact_10_exists, source_fact_20_required, source_fact_20_parties, source_fact_30_exists, source_fact_40_exists, source_fact_50_exists, source_fact_60_exists, source_fact_70_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_60_exists or source_fact_61_exists or source_fact_62_exists or source_fact_63_exists or source_fact_64_exists or source_fact_65_exists or source_fact_66_exists or source_fact_67_exists or source_fact_68_exists or source_fact_69_exists) then null::boolean else not (source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists or source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists) or (source_fact_40_exists or source_fact_41_exists or source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists or source_fact_49_exists) or exists (select from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_70_exists or source_fact_71_exists or source_fact_72_exists or source_fact_73_exists or source_fact_74_exists or source_fact_75_exists or source_fact_76_exists or source_fact_77_exists or source_fact_78_exists or source_fact_79_exists) then null::boolean else (source_fact_50_exists or source_fact_51_exists or source_fact_52_exists or source_fact_53_exists or source_fact_54_exists or source_fact_55_exists or source_fact_56_exists or source_fact_57_exists or source_fact_58_exists or source_fact_59_exists) or exists (select from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_staging_cancels_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_staging_cancels%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_50_exists boolean := false;
source_1_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_53_exists boolean := false;
source_2_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_47_exists boolean := false;
source_fact_54_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_52_exists boolean := false;
source_4_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_48_exists boolean := false;
source_fact_55_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_51_exists boolean := false;
source_6_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_49_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_15_required, source_fact_15_parties, source_fact_22_exists, source_fact_29_exists, source_fact_36_exists, source_fact_43_exists, source_fact_50_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_4_values, source_fact_11_exists, source_fact_18_required, source_fact_18_parties, source_fact_25_exists, source_fact_32_exists, source_fact_39_exists, source_fact_46_exists, source_fact_53_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_5_values, source_fact_12_exists, source_fact_19_required, source_fact_19_parties, source_fact_26_exists, source_fact_33_exists, source_fact_40_exists, source_fact_47_exists, source_fact_54_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_17_required, source_fact_17_parties, source_fact_24_exists, source_fact_31_exists, source_fact_38_exists, source_fact_45_exists, source_fact_52_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_6_values, source_fact_13_exists, source_fact_20_required, source_fact_20_parties, source_fact_27_exists, source_fact_34_exists, source_fact_41_exists, source_fact_48_exists, source_fact_55_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_2_values, source_fact_9_exists, source_fact_16_required, source_fact_16_parties, source_fact_23_exists, source_fact_30_exists, source_fact_37_exists, source_fact_44_exists, source_fact_51_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_0_values, source_fact_7_exists, source_fact_14_required, source_fact_14_parties, source_fact_21_exists, source_fact_28_exists, source_fact_35_exists, source_fact_42_exists, source_fact_49_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else not (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists or source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) or (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_49_exists or source_fact_50_exists or source_fact_51_exists or source_fact_52_exists or source_fact_53_exists or source_fact_54_exists or source_fact_55_exists) then null::boolean else (source_fact_35_exists or source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_staging_left_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_staging_left%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_25_exists boolean := false;
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_24_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_3_values, source_fact_7_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_0_values, source_fact_4_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_2_values, source_fact_6_exists, source_fact_10_required, source_fact_10_parties, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_1_values, source_fact_5_exists, source_fact_9_required, source_fact_9_parties, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists, source_fact_24_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists) then null::boolean else not (source_fact_11_exists or source_fact_12_exists or source_fact_13_exists) or (source_fact_14_exists or source_fact_15_exists or source_fact_16_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_23_exists or source_fact_24_exists or source_fact_25_exists) then null::boolean else (source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_staging_pushes_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_staging_pushes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_50_exists boolean := false;
source_1_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_53_exists boolean := false;
source_2_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_47_exists boolean := false;
source_fact_54_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_52_exists boolean := false;
source_4_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_48_exists boolean := false;
source_fact_55_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_51_exists boolean := false;
source_6_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_49_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_15_required, source_fact_15_parties, source_fact_22_exists, source_fact_29_exists, source_fact_36_exists, source_fact_43_exists, source_fact_50_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_4_values, source_fact_11_exists, source_fact_18_required, source_fact_18_parties, source_fact_25_exists, source_fact_32_exists, source_fact_39_exists, source_fact_46_exists, source_fact_53_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_5_values, source_fact_12_exists, source_fact_19_required, source_fact_19_parties, source_fact_26_exists, source_fact_33_exists, source_fact_40_exists, source_fact_47_exists, source_fact_54_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_17_required, source_fact_17_parties, source_fact_24_exists, source_fact_31_exists, source_fact_38_exists, source_fact_45_exists, source_fact_52_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_6_values, source_fact_13_exists, source_fact_20_required, source_fact_20_parties, source_fact_27_exists, source_fact_34_exists, source_fact_41_exists, source_fact_48_exists, source_fact_55_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.run is distinct from old.run) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_2_values, source_fact_9_exists, source_fact_16_required, source_fact_16_parties, source_fact_23_exists, source_fact_30_exists, source_fact_37_exists, source_fact_44_exists, source_fact_51_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging)) then
if (t.repo) is not null and (t.staging) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.staging is distinct from old.staging) then
    perform 1 from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_stagings p where (p.repo = t.repo) and (p.id = t.staging) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_0_values, source_fact_7_exists, source_fact_14_required, source_fact_14_parties, source_fact_21_exists, source_fact_28_exists, source_fact_35_exists, source_fact_42_exists, source_fact_49_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else not (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists or source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) or (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_49_exists or source_fact_50_exists or source_fact_51_exists or source_fact_52_exists or source_fact_53_exists or source_fact_54_exists or source_fact_55_exists) then null::boolean else (source_fact_35_exists or source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) or exists (select from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_stagings_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_stagings%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_50_exists boolean := false;
source_1_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_53_exists boolean := false;
source_2_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_47_exists boolean := false;
source_fact_54_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_52_exists boolean := false;
source_4_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_48_exists boolean := false;
source_fact_55_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_51_exists boolean := false;
source_6_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_49_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_15_required, source_fact_15_parties, source_fact_22_exists, source_fact_29_exists, source_fact_36_exists, source_fact_43_exists, source_fact_50_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_4_values, source_fact_11_exists, source_fact_18_required, source_fact_18_parties, source_fact_25_exists, source_fact_32_exists, source_fact_39_exists, source_fact_46_exists, source_fact_53_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_5_values, source_fact_12_exists, source_fact_19_required, source_fact_19_parties, source_fact_26_exists, source_fact_33_exists, source_fact_40_exists, source_fact_47_exists, source_fact_54_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_17_required, source_fact_17_parties, source_fact_24_exists, source_fact_31_exists, source_fact_38_exists, source_fact_45_exists, source_fact_52_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha)) then
if (t.sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.repo is distinct from old.repo or new.sha is distinct from old.sha) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_6_values, source_fact_13_exists, source_fact_20_required, source_fact_20_parties, source_fact_27_exists, source_fact_34_exists, source_fact_41_exists, source_fact_48_exists, source_fact_55_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_2_values, source_fact_9_exists, source_fact_16_required, source_fact_16_parties, source_fact_23_exists, source_fact_30_exists, source_fact_37_exists, source_fact_44_exists, source_fact_51_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.group_id is distinct from old.group_id or new.repo is distinct from old.repo)) then
if (t.repo) is not null and (t.group_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.group_id is distinct from old.group_id or new.repo is distinct from old.repo) then
    perform 1 from public.merge_bot_groups p where (p.repo = t.repo) and (p.id = t.group_id) order by p.repo, p.id for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.merge_bot_groups p where (p.repo = t.repo) and (p.id = t.group_id) order by p.repo, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_0_values, source_fact_7_exists, source_fact_14_required, source_fact_14_parties, source_fact_21_exists, source_fact_28_exists, source_fact_35_exists, source_fact_42_exists, source_fact_49_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists) then null::boolean else not (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists or source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists) or (source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_49_exists or source_fact_50_exists or source_fact_51_exists or source_fact_52_exists or source_fact_53_exists or source_fact_54_exists or source_fact_55_exists) then null::boolean else (source_fact_35_exists or source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_tells_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_tells%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_bot_tree_checks_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_bot_tree_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_45_exists boolean := false;
source_fact_54_exists boolean := false;
source_fact_63_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_46_exists boolean := false;
source_fact_55_exists boolean := false;
source_fact_64_exists boolean := false;
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_21_required boolean := false; source_fact_21_parties text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_48_exists boolean := false;
source_fact_57_exists boolean := false;
source_fact_66_exists boolean := false;
source_3_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_51_exists boolean := false;
source_fact_60_exists boolean := false;
source_fact_69_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_23_required boolean := false; source_fact_23_parties text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_50_exists boolean := false;
source_fact_59_exists boolean := false;
source_fact_68_exists boolean := false;
source_5_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_17_exists boolean := false;
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_fact_44_exists boolean := false;
source_fact_53_exists boolean := false;
source_fact_62_exists boolean := false;
source_fact_71_exists boolean := false;
source_6_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_20_required boolean := false; source_fact_20_parties text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_47_exists boolean := false;
source_fact_56_exists boolean := false;
source_fact_65_exists boolean := false;
source_7_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_22_required boolean := false; source_fact_22_parties text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_49_exists boolean := false;
source_fact_58_exists boolean := false;
source_fact_67_exists boolean := false;
source_8_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_16_exists boolean := false;
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_fact_34_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_52_exists boolean := false;
source_fact_61_exists boolean := false;
source_fact_70_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_9_exists, source_fact_18_required, source_fact_18_parties, source_fact_27_exists, source_fact_36_exists, source_fact_45_exists, source_fact_54_exists, source_fact_63_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_10_exists, source_fact_19_required, source_fact_19_parties, source_fact_28_exists, source_fact_37_exists, source_fact_46_exists, source_fact_55_exists, source_fact_64_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_3_values, source_fact_12_exists, source_fact_21_required, source_fact_21_parties, source_fact_30_exists, source_fact_39_exists, source_fact_48_exists, source_fact_57_exists, source_fact_66_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_6_values, source_fact_15_exists, source_fact_24_required, source_fact_24_parties, source_fact_33_exists, source_fact_42_exists, source_fact_51_exists, source_fact_60_exists, source_fact_69_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_5_values, source_fact_14_exists, source_fact_23_required, source_fact_23_parties, source_fact_32_exists, source_fact_41_exists, source_fact_50_exists, source_fact_59_exists, source_fact_68_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_8_values, source_fact_17_exists, source_fact_26_required, source_fact_26_parties, source_fact_35_exists, source_fact_44_exists, source_fact_53_exists, source_fact_62_exists, source_fact_71_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_2_values, source_fact_11_exists, source_fact_20_required, source_fact_20_parties, source_fact_29_exists, source_fact_38_exists, source_fact_47_exists, source_fact_56_exists, source_fact_65_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.members is distinct from old.members or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select
	case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint end
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_7_present, source_fact_4_values, source_fact_13_exists, source_fact_22_required, source_fact_22_parties, source_fact_31_exists, source_fact_40_exists, source_fact_49_exists, source_fact_58_exists, source_fact_67_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_8_present, source_fact_7_values, source_fact_16_exists, source_fact_25_required, source_fact_25_parties, source_fact_34_exists, source_fact_43_exists, source_fact_52_exists, source_fact_61_exists, source_fact_70_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select source_fact_20_parties as parties where source_fact_20_required union all select source_fact_21_parties as parties where source_fact_21_required union all select source_fact_22_parties as parties where source_fact_22_required union all select source_fact_23_parties as parties where source_fact_23_required union all select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_54_exists or source_fact_55_exists or source_fact_56_exists or source_fact_57_exists or source_fact_58_exists or source_fact_59_exists or source_fact_60_exists or source_fact_61_exists or source_fact_62_exists) then null::boolean else not (source_fact_27_exists or source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists) or (source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists or source_fact_42_exists or source_fact_43_exists or source_fact_44_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(coalesce(t.members, '[]'::jsonb), '$[*].number') || to_jsonb(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_63_exists or source_fact_64_exists or source_fact_65_exists or source_fact_66_exists or source_fact_67_exists or source_fact_68_exists or source_fact_69_exists or source_fact_70_exists or source_fact_71_exists) then null::boolean else (source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists or source_fact_49_exists or source_fact_50_exists or source_fact_51_exists or source_fact_52_exists or source_fact_53_exists) or exists (select from jsonb_array_elements(jsonb_path_query_array(coalesce(t.members, '[]'::jsonb), '$[*].number') || to_jsonb(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_window_events_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_window_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_window_label_writes_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_window_label_writes%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_window_merge_groups_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_window_merge_groups%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_12_required boolean := false; source_fact_12_parties text[] := '{}'::text[];
source_fact_18_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_42_exists boolean := false;
source_1_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_45_exists boolean := false;
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_46_exists boolean := false;
source_3_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_44_exists boolean := false;
source_4_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_47_exists boolean := false;
source_5_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_13_required boolean := false; source_fact_13_parties text[] := '{}'::text[];
source_fact_19_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_43_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_6_exists, source_fact_12_required, source_fact_12_parties, source_fact_18_exists, source_fact_24_exists, source_fact_30_exists, source_fact_36_exists, source_fact_42_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (lower(p.repo) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_3_values, source_fact_9_exists, source_fact_15_required, source_fact_15_parties, source_fact_21_exists, source_fact_27_exists, source_fact_33_exists, source_fact_39_exists, source_fact_45_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.read_via is not null) and (lower(p.read_via) = lower(t.repo)) and ((p.head_sha = t.head_sha
	or p.number = any(array(select former.number from public.pull_request_former_heads former where former.head_sha = t.head_sha))
		and p.number = any(array(select former.number from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.head_sha = t.head_sha)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_4_values, source_fact_10_exists, source_fact_16_required, source_fact_16_parties, source_fact_22_exists, source_fact_28_exists, source_fact_34_exists, source_fact_40_exists, source_fact_46_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.repo = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_2_values, source_fact_8_exists, source_fact_14_required, source_fact_14_parties, source_fact_20_exists, source_fact_26_exists, source_fact_32_exists, source_fact_38_exists, source_fact_44_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo)) then
if (t.head_sha) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_sha is distinct from old.head_sha or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_item_heads p where (p.head_sha = t.head_sha) and ((p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo))) order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_5_values, source_fact_11_exists, source_fact_17_required, source_fact_17_parties, source_fact_23_exists, source_fact_29_exists, source_fact_35_exists, source_fact_41_exists, source_fact_47_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.head_ref is distinct from old.head_ref or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (lower(p.repo) = lower(t.repo)) and (p.number = any(array(select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)))) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_1_values, source_fact_7_exists, source_fact_13_required, source_fact_13_parties, source_fact_19_exists, source_fact_25_exists, source_fact_31_exists, source_fact_37_exists, source_fact_43_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_12_parties as parties where source_fact_12_required union all select source_fact_13_parties as parties where source_fact_13_required union all select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_36_exists or source_fact_37_exists or source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists) then null::boolean else not (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) or (source_fact_24_exists or source_fact_25_exists or source_fact_26_exists or source_fact_27_exists or source_fact_28_exists or source_fact_29_exists) or exists (select from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_42_exists or source_fact_43_exists or source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists) then null::boolean else (source_fact_30_exists or source_fact_31_exists or source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists) or exists (select from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.merge_window_stack_lending_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.merge_window_stack_lending%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_required boolean := false; source_fact_14_parties text[] := '{}'::text[];
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_38_exists boolean := false;
source_fact_44_exists boolean := false;
source_2_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_required boolean := false; source_fact_17_parties text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_35_exists boolean := false;
source_fact_41_exists boolean := false;
source_fact_47_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_required boolean := false; source_fact_16_parties text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_34_exists boolean := false;
source_fact_40_exists boolean := false;
source_fact_46_exists boolean := false;
source_4_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_19_required boolean := false; source_fact_19_parties text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_37_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_49_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_39_exists boolean := false;
source_fact_45_exists boolean := false;
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_18_required boolean := false; source_fact_18_parties text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_36_exists boolean := false;
source_fact_42_exists boolean := false;
source_fact_48_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.lower_issue, t.lender_issue)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_7_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo)) then
if (t.lower_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.lower_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.lower_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_8_exists, source_fact_14_required, source_fact_14_parties, source_fact_20_exists, source_fact_26_exists, source_fact_32_exists, source_fact_38_exists, source_fact_44_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo)) then
if (t.lender_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.lender_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.lender_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_4_values, source_fact_11_exists, source_fact_17_required, source_fact_17_parties, source_fact_23_exists, source_fact_29_exists, source_fact_35_exists, source_fact_41_exists, source_fact_47_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo)) then
if (t.lower_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lower_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_3_values, source_fact_10_exists, source_fact_16_required, source_fact_16_parties, source_fact_22_exists, source_fact_28_exists, source_fact_34_exists, source_fact_40_exists, source_fact_46_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo)) then
if (t.lender_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.lender_pr) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_4_present, source_fact_6_values, source_fact_13_exists, source_fact_19_required, source_fact_19_parties, source_fact_25_exists, source_fact_31_exists, source_fact_37_exists, source_fact_43_exists, source_fact_49_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo)) then
if (t.lower_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lower_pr is distinct from old.lower_pr or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.lower_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.lower_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_5_present, source_fact_2_values, source_fact_9_exists, source_fact_15_required, source_fact_15_parties, source_fact_21_exists, source_fact_27_exists, source_fact_33_exists, source_fact_39_exists, source_fact_45_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo)) then
if (t.lender_pr) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.lender_pr is distinct from old.lender_pr or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.lender_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.lender_pr) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_6_present, source_fact_5_values, source_fact_12_exists, source_fact_18_required, source_fact_18_parties, source_fact_24_exists, source_fact_30_exists, source_fact_36_exists, source_fact_42_exists, source_fact_48_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_14_parties as parties where source_fact_14_required union all select source_fact_15_parties as parties where source_fact_15_required union all select source_fact_16_parties as parties where source_fact_16_required union all select source_fact_17_parties as parties where source_fact_17_required union all select source_fact_18_parties as parties where source_fact_18_required union all select source_fact_19_parties as parties where source_fact_19_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_38_exists or source_fact_39_exists or source_fact_40_exists or source_fact_41_exists or source_fact_42_exists or source_fact_43_exists) then null::boolean else not (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists or source_fact_23_exists or source_fact_24_exists or source_fact_25_exists) or (source_fact_26_exists or source_fact_27_exists or source_fact_28_exists or source_fact_29_exists or source_fact_30_exists or source_fact_31_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_44_exists or source_fact_45_exists or source_fact_46_exists or source_fact_47_exists or source_fact_48_exists or source_fact_49_exists) then null::boolean else (source_fact_32_exists or source_fact_33_exists or source_fact_34_exists or source_fact_35_exists or source_fact_36_exists or source_fact_37_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.lower_pr, t.lender_pr)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_attribution_moves_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_attribution_moves%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_7_exists boolean := false;
source_fact_10_required boolean := false; source_fact_10_parties text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_25_exists boolean := false;
source_3_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_24_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key in (t.from_key, t.to_key)) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_0_values, source_fact_4_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_1_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_3_values, source_fact_7_exists, source_fact_10_required, source_fact_10_parties, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_3_present, source_fact_2_values, source_fact_6_exists, source_fact_9_required, source_fact_9_parties, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists, source_fact_24_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select source_fact_10_parties as parties where source_fact_10_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_20_exists or source_fact_21_exists or source_fact_22_exists) then null::boolean else not (source_fact_11_exists or source_fact_12_exists or source_fact_13_exists) or (source_fact_14_exists or source_fact_15_exists or source_fact_16_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_23_exists or source_fact_24_exists or source_fact_25_exists) then null::boolean else (source_fact_17_exists or source_fact_18_exists or source_fact_19_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_event_window_checks_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_event_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_former_heads_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_former_heads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_link_reads_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_link_reads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_reads_owed_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_reads_owed%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_reviews_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_reviews%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_window_checks_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_window_checks%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_window_facts_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_window_facts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
CREATE OR REPLACE FUNCTION public.pull_request_window_files_row_security_stamp()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
declare
  t public.pull_request_window_files%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_12_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_21_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_23_exists boolean := false;
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_22_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_heads p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_0_present, source_fact_0_values, source_fact_3_exists, source_fact_6_required, source_fact_6_parties, source_fact_9_exists, source_fact_12_exists, source_fact_15_exists, source_fact_18_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.pull_request_items p where (p.number = t.number) and (p.repo = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_1_present, source_fact_2_values, source_fact_5_exists, source_fact_8_required, source_fact_8_parties, source_fact_11_exists, source_fact_14_exists, source_fact_17_exists, source_fact_20_exists, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo)) then
if (t.number) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.number is distinct from old.number or new.repo is distinct from old.repo) then
    perform 1 from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number for key share;
  end if;
  with source_rows as materialized (select p.source_rule_required, p.target_owner_required, p.target_parties, p.target_project_keys, p.words_unread from public.delivery_pull_requests p where (p.number = t.number) and (lower(p.repo) = lower(t.repo)) order by p.repo, p.number) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from source_rows p), exists (select from source_rows p where p.source_rule_required), exists (select from source_rows p where p.words_unread), exists (select from source_rows p where p.source_rule_required is null), exists (select from source_rows p where p.words_unread is null) into source_2_present, source_fact_1_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_10_exists, source_fact_13_exists, source_fact_16_exists, source_fact_19_exists, source_fact_22_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select null::text as project where false) copied where project is not null and project <> '' order by project);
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
select * into k from (select case when (not (not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, case when (source_fact_18_exists or source_fact_19_exists or source_fact_20_exists) then null::boolean else not (source_fact_9_exists or source_fact_10_exists or source_fact_11_exists) or (source_fact_12_exists or source_fact_13_exists or source_fact_14_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_source_rule_required, case when (source_fact_21_exists or source_fact_22_exists or source_fact_23_exists) then null::boolean else (source_fact_15_exists or source_fact_16_exists or source_fact_17_exists) or exists (select from jsonb_array_elements(jsonb_build_array(t.number)) listed(number) where listed.number not in ('0', 'null') and not exists (select from public.pull_request_items item where item.repo = lower(t.repo) and item.number = case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end)) end as key_words_unread from (values (0)) one) expected;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.source_rule_required := k.key_source_rule_required;
new.words_unread := k.key_words_unread;
return new;
end
$function$;
alter table public.pull_request_heads enable trigger zz_row_security_propagate;
alter table public.delivery_pull_requests enable trigger zz_row_security_propagate;
