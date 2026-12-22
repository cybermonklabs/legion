-- A parked tree's member that a person moves under a live tree keeps its generation, and the two
-- trees can stand at the same run number, so the generation and the tree generation alone cannot
-- tell a delivery credit rendered in the member's old placement from one rendered in its new one.
-- design_news_placement counts the member's moves; a credit counts only while the placement it was
-- rendered at is the member's current one. A credit with no placement mark was rendered before the
-- first such move, at placement 0.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped, in its place among the ways back of a rollback to a release that does not hold
-- this migration ("The ways back a rollback runs" in docs/kubernetes.md). It puts back
-- design_news_credits, design_news_openings and the four-argument design_news_current as
-- 20261204000400_tree_run wrote them, drops the five-argument design_news_current and the column,
-- and deletes this migration's schema_version row, so the roll forward applies this file again.
-- After it, a member moved between trees at the same run number can be told an item of design news
-- again, since the release before cannot tell its two placements apart. It also deletes each
-- unsent controller notice of the kinds child-release-stalled and tree-member-moved, which this
-- release queues for the controller and the release before refuses at every attempt; the
-- architect's child-release-stalled notices stay, since that release reads them. Each statement
-- runs again with no error.
--
-- begin;
-- create or replace function design_news_credits(carried jsonb)
--   returns table (issue text, audience text, agent text, link jsonb) language sql stable as $$
--   select item.issue, item.audience, coalesce(item.agent, ''), jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
--   from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
--     as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint)
--   where design_news_current(item.issue, item.audience, item.generation, item.tree_generation)
-- $$;
-- create or replace function design_news_openings(carried jsonb)
--   returns table (issue text, audience text, agent text, seq integer) language sql stable as $$
--   select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq
--   from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
--     as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint)
--   where not coalesce(opened.closed, false) and design_news_current(opened.issue, opened.audience, opened.generation, opened.tree_generation)
-- $$;
-- create or replace function design_news_current(told_issue text, told_audience text, told_generation bigint, told_tree_generation bigint)
--   returns boolean language sql stable as $$
--   select exists (select 1 from issues owner join issues root on root.key = owner.tree
--     where owner.key = told_issue and root.tree_generation = told_tree_generation
--       and case when told_audience = 'architect' and owner.key = owner.tree then owner.tree_generation else owner.generation end = told_generation)
-- $$;
-- drop function if exists design_news_current(text, text, bigint, bigint, bigint);
-- alter table issues drop column if exists design_news_placement;
-- delete from outbox where kind = 'controller_notice' and payload->>'kind' in ('child-release-stalled', 'tree-member-moved');
-- delete from schema_version where version = 20261221122153;
-- commit;
alter table issues add column design_news_placement bigint not null default 0;

create function design_news_current(told_issue text, told_audience text, told_generation bigint,
  told_tree_generation bigint, told_placement bigint) returns boolean language sql stable as $$
  select exists (select 1 from issues owner join issues root on root.key = owner.tree
    where owner.key = told_issue and root.tree_generation = told_tree_generation
      and case when told_audience = 'architect' and owner.key = owner.tree then owner.tree_generation else owner.generation end = told_generation
      and owner.design_news_placement = coalesce(told_placement, 0))
$$;

create or replace function design_news_current(told_issue text, told_audience text, told_generation bigint,
  told_tree_generation bigint) returns boolean language sql stable as $$
  select design_news_current(told_issue, told_audience, told_generation, told_tree_generation, 0)
$$;

create or replace function design_news_credits(carried jsonb)
  returns table (issue text, audience text, agent text, link jsonb) language sql stable as $$
  select item.issue, item.audience, coalesce(item.agent, ''), jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to")
  from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
    as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint, placement bigint)
  where design_news_current(item.issue, item.audience, item.generation, item.tree_generation, item.placement)
$$;

create or replace function design_news_openings(carried jsonb)
  returns table (issue text, audience text, agent text, seq integer) language sql stable as $$
  select opened.issue, opened.audience, coalesce(opened.agent, ''), opened.seq
  from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
    as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint, placement bigint)
  where not coalesce(opened.closed, false)
    and design_news_current(opened.issue, opened.audience, opened.generation, opened.tree_generation, opened.placement)
$$;
