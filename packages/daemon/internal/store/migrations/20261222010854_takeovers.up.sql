-- The earlier daemon cannot honor a transferred manager or recover a pending takeover.
-- The outbox holds rows for every project that shares the database. Stop every daemon that
-- uses it before running this migration or its way back. Restart all of them on the same
-- release. If the way back refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from take_ins where kind = 'takeover' and state in ('pending', 'taken')) then
--     raise exception 'cannot roll back while a takeover is pending or after one has transferred management';
--   end if;
--   if exists (select 1 from outbox where kind in ('supervise', 'issue_suspend', 'workspace_remove')
--       and (payload ? 'lifecycleTree' or (kind = 'workspace_remove' and payload ? 'retiredEpoch'))) then
--     raise exception 'cannot roll back while a queued stop or removal names its governing tree or retired epoch';
--   end if;
--   if exists (select 1 from step_starts where handoff_tree_run = -1) then
--     raise exception 'cannot roll back while a takeover attempt can have a handoff receipt under its saved attempt key';
--   end if;
-- end $$;
-- update outbox set payload = jsonb_set(payload, '{op}', '"suspend"')
--   where kind = 'supervise' and payload->>'op' = 'tree_linger_suspend';
-- delete from take_ins where kind = 'takeover';
-- do $$ begin
--   if exists (select 1 from issues where design_news_moved)
--     or exists (select 1 from design_news_told told join issues owner on owner.key = told.issue
--       where told.lifecycle_tree <> owner.tree)
--     or exists (
--       select 1 from (
--         select design_news as news from pending_task_deliveries where design_news is not null
--         union all select carried_news from pending_task_deliveries where carried_news is not null
--         union all select carried from design_news_inherited
--       ) delivery
--       cross join lateral jsonb_array_elements(coalesce(delivery.news->'items', '[]'::jsonb)
--         || coalesce(delivery.news->'openings', '[]'::jsonb)) item
--       left join issues owner on owner.key = item->>'issue'
--       where item ? 'lifecycle_tree' and (item->>'lifecycle_tree') is distinct from owner.tree
--     ) then
--     raise exception 'cannot roll back design news with a different governing and physical tree';
--   end if;
-- end $$;
-- drop function design_news_told_in(text);
-- drop function design_news_credits(jsonb);
-- drop function design_news_openings(jsonb);
-- drop function design_news_credit_tree(text, text, text, bigint, bigint);
-- drop function design_news_opening_told(text, text, text, integer, bigint, text);
-- drop function design_news_folded(text, text, text, text, jsonb, timestamptz, text);
-- drop function design_news_recipient(text, text, text, text);
-- alter table design_news_inherited drop constraint design_news_inherited_told_scope_fkey,
--   drop constraint design_news_inherited_pkey, drop column lifecycle_tree,
--   add primary key (issue, audience, agent, claim_token, confirmed_at);
-- alter table design_news_told drop constraint design_news_told_pkey, drop column lifecycle_tree,
--   add primary key (issue, audience, agent);
-- alter table design_news_inherited add foreign key (issue, audience, agent)
--   references design_news_told (issue, audience, agent) on delete cascade;
-- create function design_news_current(told_issue text, told_audience text, told_generation bigint, told_tree_generation bigint)
--   returns boolean language sql stable as $$
--   select exists (select 1 from issues owner join issues root on root.key = owner.tree
--     where owner.key = told_issue and root.tree_generation = told_tree_generation
--       and case when told_audience = 'architect' and owner.key = owner.tree then owner.tree_generation else owner.generation end = told_generation)
-- $$;
-- create function design_news_recipient(told_issue text, told_audience text, told_agent text)
--   returns text language sql stable as $$
--   select case when told_audience = 'holder' and told_agent <> '' and not exists (select 1 from design_news_told told
--       where told.issue = told_issue and told.audience = told_audience and told.agent = told_agent)
--     then '' else told_agent end
-- $$;
-- create function design_news_folded(told_issue text, told_audience text, told_agent text, told_session text, links jsonb,
--   at timestamptz) returns void language plpgsql as $$
-- declare
--   recipient text := design_news_recipient(told_issue, told_audience, told_agent);
--   own boolean := recipient <> '' and recipient = told_agent;
--   waiting jsonb;
--   known jsonb;
-- begin
--   insert into design_news_told (issue, audience, agent, told_at) values (told_issue, told_audience, recipient, at)
--     on conflict (issue, audience, agent) do nothing;
--   select told.unreached || coalesce(links, '[]'::jsonb), told.versions into waiting, known
--     from design_news_told told where told.issue = told_issue and told.audience = told_audience and told.agent = recipient
--     for update;
--   known := design_news_known(known, waiting);
--   update design_news_told set versions = known, told_at = at,
--     unreached = coalesce((select jsonb_agg(distinct credit) from jsonb_array_elements(waiting) credit
--       where coalesce((known ->> (credit ->> 'step'))::int < (credit ->> 'to')::int, true)), '[]'::jsonb),
--     session = case when own and session = '' then coalesce(told_session, '') else session end
--     where issue = told_issue and audience = told_audience and agent = recipient;
-- end
-- $$;
-- create or replace function design_news_opening_settled(told_issue text, told_audience text, told_agent text, owed boolean)
--   returns void language plpgsql as $$
-- declare
--   recipient text := design_news_recipient(told_issue, told_audience, told_agent);
-- begin
--   if owed then
--     insert into design_news_told as told (issue, audience, agent, opening_owed, opening_seq, opening_mark)
--       values (told_issue, told_audience, recipient, true, 1, nextval('design_news_opening_marks'))
--       on conflict (issue, audience, agent) do update set opening_owed = true, opening_seq = told.opening_seq + 1,
--         opening_mark = excluded.opening_mark;
--   else
--     update design_news_told set opening_owed = false, opening_seq = opening_seq + 1,
--       opening_mark = nextval('design_news_opening_marks')
--       where issue = told_issue and audience = told_audience and agent = recipient;
--   end if;
-- end
-- $$;
-- create function design_news_opening_told(told_issue text, told_audience text, told_agent text, told_seq integer,
--   told_mark bigint) returns void language sql as $$
--   update design_news_told set opening_owed = false, opening_mark = told_mark
--     where issue = told_issue and audience = told_audience and agent = design_news_recipient(told_issue, told_audience, told_agent)
--       and opening_seq = told_seq and opening_owed
-- $$;
-- create function design_news_credits(carried jsonb)
--   returns table (issue text, audience text, agent text, link jsonb) language sql stable as $$
--   select item.issue, item.audience, coalesce(item.agent, ''), jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
--   from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
--     as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint)
--   where design_news_current(item.issue, item.audience, item.generation, item.tree_generation)
-- $$;
-- create function design_news_openings(carried jsonb)
--   returns table (issue text, audience text, agent text, seq integer) language sql stable as $$
--   select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq
--   from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
--     as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint)
--   where not coalesce(opened.closed, false) and design_news_current(opened.issue, opened.audience, opened.generation, opened.tree_generation)
-- $$;
-- create function design_news_told_in(tree text)
--   returns table (issue text, audience text, agent text, session text, versions jsonb, opening_owed boolean, opening_seq integer,
--     opening_mark bigint, told_at timestamptz)
--   language sql stable as $$
--   with member as (select owner.key from issues owner where owner.tree = $1),
--   standing as (select carried, mark from design_news_standing()),
--   credit as (
--     select credited.issue, credited.audience, design_news_recipient(credited.issue, credited.audience, credited.agent) as agent,
--       credited.link
--     from standing cross join design_news_credits(standing.carried) credited
--     where credited.issue in (select member.key from member)),
--   cleared as (
--     select opened.issue, opened.audience, design_news_recipient(opened.issue, opened.audience, opened.agent) as agent, opened.seq,
--       standing.mark
--     from standing cross join design_news_openings(standing.carried) opened
--     where opened.issue in (select member.key from member)),
--   pair as (
--     select told.issue, told.audience, told.agent from design_news_told told where told.issue in (select member.key from member)
--     union
--     select credit.issue, credit.audience, credit.agent from credit)
--   select pair.issue, pair.audience, pair.agent, coalesce(told.session, ''),
--     design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
--       || coalesce((select jsonb_agg(credit.link) from credit
--         where credit.issue = pair.issue and credit.audience = pair.audience and credit.agent = pair.agent), '[]'::jsonb)),
--     coalesce(told.opening_owed, false) and clear.mark is null,
--     coalesce(told.opening_seq, 0),
--     coalesce(clear.mark, told.opening_mark, 0),
--     told.told_at
--   from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience and told.agent = pair.agent
--   left join lateral (select max(cleared.mark) as mark from cleared
--     where cleared.issue = pair.issue and cleared.audience = pair.audience and cleared.agent = pair.agent
--       and cleared.seq = told.opening_seq and told.opening_owed) clear on true
--   order by pair.issue, pair.audience, pair.agent
-- $$;
-- drop function design_news_scope(text);
-- alter table issues drop column design_news_moved;
-- alter table run_retros drop column recipient_root;
-- alter table step_starts drop column handoff_tree_run;
-- drop table issue_managers, takeover_acknowledgements;
-- alter table take_ins alter column parent set not null, drop column kind, drop column revision, drop column acknowledged;
-- delete from schema_version where version = 20261222010854;
-- commit;
alter table take_ins
    add column kind text not null default 'take_in' check (kind in ('take_in', 'takeover')),
    add column revision bigint not null default 0,
    add column acknowledged text[] not null default '{}',
    alter column parent drop not null;

create table takeover_acknowledgements (
    operation uuid not null,
    session text not null,
    issue text not null,
    tree text not null,
    parent text not null default '',
    revision bigint not null,
    primary key (operation, session)
);

create table issue_managers (
    issue text primary key,
    tree text not null,
    managed_away boolean not null default false,
    ending_session text not null default '',
    operation uuid not null
);

create index issue_managers_tree on issue_managers (tree);

-- Preserve the architect addressed by a retro separately from the environment it keeps open.
alter table run_retros add column recipient_root text;
update run_retros set recipient_root = tree where opened_at is not null or retro_started_at is not null;
create index run_retros_recipient_opened on run_retros ((coalesce(recipient_root, tree)), ended_at)
    where opened_at is not null;

-- A transferred attempt keeps its original completion key. New attempts that still share
-- its generation use their own saved step identity.
alter table step_starts add column handoff_tree_run bigint not null default 0 check (handoff_tree_run >= -1);

-- Prior releases identify a queued linger suspension only by the writer's reason text.
update outbox set payload = jsonb_set(payload, '{op}', '"tree_linger_suspend"')
    where kind = 'supervise' and payload->>'op' = 'suspend'
      and payload->>'reason' = ('the tree of ' || (payload->>'tree') || ' lingers');

-- A told row belongs to the lifecycle that approved the design. Moving management does not
-- rewrite the old ledger, and folding a credit already read in another transaction can only
-- write that credit's own scope, not the issue's current one.
alter table issues add column design_news_moved boolean not null default false;
alter table design_news_told add column lifecycle_tree text;
alter table design_news_inherited add column lifecycle_tree text;
update design_news_told told set lifecycle_tree = owner.tree from issues owner where owner.key = told.issue;
update design_news_inherited inherited set lifecycle_tree = owner.tree from issues owner where owner.key = inherited.issue;
alter table design_news_inherited drop constraint design_news_inherited_issue_audience_agent_fkey,
    drop constraint design_news_inherited_pkey, alter column lifecycle_tree set not null,
    add primary key (issue, audience, agent, lifecycle_tree, claim_token, confirmed_at);
alter table design_news_told drop constraint design_news_told_pkey, alter column lifecycle_tree set not null,
    add primary key (issue, audience, agent, lifecycle_tree);
alter table design_news_inherited add constraint design_news_inherited_told_scope_fkey
    foreign key (issue, audience, agent, lifecycle_tree)
    references design_news_told (issue, audience, agent, lifecycle_tree) on delete cascade;

drop function design_news_told_in(text);
drop function design_news_credits(jsonb);
drop function design_news_openings(jsonb);
drop function design_news_current(text, text, bigint, bigint);
drop function design_news_folded(text, text, text, text, jsonb, timestamptz);
drop function design_news_opening_told(text, text, text, integer, bigint);
drop function design_news_recipient(text, text, text);

create function design_news_scope(told_issue text) returns text language sql stable as $$
  select case when manager.managed_away then manager.tree else owner.tree end
  from issues owner left join issue_managers manager on manager.issue = owner.key
  where owner.key = told_issue
$$;

-- Return the scope read by this check. Both the provisional reader and final writer must use
-- that value, even if a concurrent transfer changes the lifecycle before a fold takes its row.
-- An untagged credit predates the new scope field and cannot cross a lifecycle move or join.
create function design_news_credit_tree(told_issue text, told_audience text, told_tree text,
  told_generation bigint, told_tree_generation bigint) returns text language sql stable as $$
  select root.key
  from issues owner left join issue_managers manager on manager.issue = owner.key
  join issues root on root.key = case when manager.managed_away then manager.tree else owner.tree end
  where owner.key = told_issue and root.tree_generation = told_tree_generation
    and case when told_audience = 'architect' and owner.key = root.key then root.tree_generation else owner.generation end = told_generation
    and (root.key = told_tree or (told_tree is null and not owner.design_news_moved and root.key = owner.tree))
$$;

create function design_news_recipient(told_issue text, told_audience text, told_agent text, told_tree text)
  returns text language sql stable as $$
  select case when told_audience = 'holder' and told_agent <> '' and not exists (select 1 from design_news_told told
      where told.issue = told_issue and told.audience = told_audience and told.agent = told_agent and told.lifecycle_tree = told_tree)
    then '' else told_agent end
$$;

create function design_news_folded(told_issue text, told_audience text, told_agent text, told_session text, links jsonb,
  at timestamptz, told_tree text) returns void language plpgsql as $$
declare
  recipient text := design_news_recipient(told_issue, told_audience, told_agent, told_tree);
  own boolean := recipient <> '' and recipient = told_agent;
  waiting jsonb;
  known jsonb;
begin
  insert into design_news_told (issue, audience, agent, lifecycle_tree, told_at)
    values (told_issue, told_audience, recipient, told_tree, at)
    on conflict (issue, audience, agent, lifecycle_tree) do nothing;
  select told.unreached || coalesce(links, '[]'::jsonb), told.versions into waiting, known
    from design_news_told told
    where told.issue = told_issue and told.audience = told_audience and told.agent = recipient and told.lifecycle_tree = told_tree
    for update;
  known := design_news_known(known, waiting);
  update design_news_told set versions = known, told_at = at,
    unreached = coalesce((select jsonb_agg(distinct credit) from jsonb_array_elements(waiting) credit
      where coalesce((known ->> (credit ->> 'step'))::int < (credit ->> 'to')::int, true)), '[]'::jsonb),
    session = case when own and session = '' then coalesce(told_session, '') else session end
    where issue = told_issue and audience = told_audience and agent = recipient and lifecycle_tree = told_tree;
end
$$;

create or replace function design_news_opening_settled(told_issue text, told_audience text, told_agent text, owed boolean)
  returns void language plpgsql as $$
declare
  tree text := design_news_scope(told_issue);
  recipient text := design_news_recipient(told_issue, told_audience, told_agent, tree);
begin
  if owed then
    insert into design_news_told as told (issue, audience, agent, lifecycle_tree, opening_owed, opening_seq, opening_mark)
      values (told_issue, told_audience, recipient, tree, true, 1, nextval('design_news_opening_marks'))
      on conflict (issue, audience, agent, lifecycle_tree) do update set opening_owed = true, opening_seq = told.opening_seq + 1,
        opening_mark = excluded.opening_mark;
  else
    update design_news_told set opening_owed = false, opening_seq = opening_seq + 1,
      opening_mark = nextval('design_news_opening_marks')
      where issue = told_issue and audience = told_audience and agent = recipient and lifecycle_tree = tree;
  end if;
end
$$;

create function design_news_opening_told(told_issue text, told_audience text, told_agent text, told_seq integer,
  told_mark bigint, told_tree text) returns void language sql as $$
  update design_news_told set opening_owed = false, opening_mark = told_mark
    where issue = told_issue and audience = told_audience
      and agent = design_news_recipient(told_issue, told_audience, told_agent, told_tree)
      and lifecycle_tree = told_tree and opening_seq = told_seq and opening_owed
$$;

create function design_news_credits(carried jsonb)
  returns table (issue text, audience text, agent text, link jsonb, lifecycle_tree text) language sql stable as $$
  select item.issue, item.audience, coalesce(item.agent, ''),
    jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to"), scope.tree
  from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
    as item (issue text, audience text, agent text, step text, "from" int, "to" int,
      generation bigint, tree_generation bigint, lifecycle_tree text)
  cross join lateral design_news_credit_tree(item.issue, item.audience, item.lifecycle_tree, item.generation, item.tree_generation) as scope(tree)
  where scope.tree is not null
$$;

create function design_news_openings(carried jsonb)
  returns table (issue text, audience text, agent text, seq integer, lifecycle_tree text) language sql stable as $$
  select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq, scope.tree
  from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
    as opened (issue text, audience text, agent text, seq int, closed boolean,
      generation bigint, tree_generation bigint, lifecycle_tree text)
  cross join lateral design_news_credit_tree(opened.issue, opened.audience, opened.lifecycle_tree,
    opened.generation, opened.tree_generation) as scope(tree)
  where not coalesce(opened.closed, false) and scope.tree is not null
$$;

create function design_news_told_in(tree text)
  returns table (issue text, audience text, agent text, session text, versions jsonb, opening_owed boolean, opening_seq integer,
    opening_mark bigint, told_at timestamptz)
  language sql stable as $$
  with member as (
    select owner.key from issues owner where owner.tree = $1 and not exists (
      select 1 from issue_managers manager where manager.issue = owner.key and manager.managed_away)
    union all
    select manager.issue from issue_managers manager where manager.tree = $1 and manager.managed_away),
  standing as (select carried, mark from design_news_standing()),
  credit as (
    select credited.issue, credited.audience, design_news_recipient(credited.issue, credited.audience, credited.agent, $1) as agent,
      credited.link
    from standing cross join design_news_credits(standing.carried) credited
    where credited.lifecycle_tree = $1),
  cleared as (
    select opened.issue, opened.audience, design_news_recipient(opened.issue, opened.audience, opened.agent, $1) as agent, opened.seq,
      standing.mark
    from standing cross join design_news_openings(standing.carried) opened
    where opened.lifecycle_tree = $1),
  pair as (
    select told.issue, told.audience, told.agent from design_news_told told
    where told.lifecycle_tree = $1 and told.issue in (select member.key from member)
    union
    select credit.issue, credit.audience, credit.agent from credit)
  select pair.issue, pair.audience, pair.agent, coalesce(told.session, ''),
    design_news_known(coalesce(told.versions, '{}'::jsonb), coalesce(told.unreached, '[]'::jsonb)
      || coalesce((select jsonb_agg(credit.link) from credit
        where credit.issue = pair.issue and credit.audience = pair.audience and credit.agent = pair.agent), '[]'::jsonb)),
    coalesce(told.opening_owed, false) and clear.mark is null,
    coalesce(told.opening_seq, 0),
    coalesce(clear.mark, told.opening_mark, 0),
    told.told_at
  from pair left join design_news_told told on told.issue = pair.issue and told.audience = pair.audience
    and told.agent = pair.agent and told.lifecycle_tree = $1
  left join lateral (select max(cleared.mark) as mark from cleared
    where cleared.issue = pair.issue and cleared.audience = pair.audience and cleared.agent = pair.agent
      and cleared.seq = told.opening_seq and told.opening_owed) clear on true
  order by pair.issue, pair.audience, pair.agent
$$;
