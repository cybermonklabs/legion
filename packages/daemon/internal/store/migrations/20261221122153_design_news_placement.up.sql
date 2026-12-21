-- Two different trees may have the same run number. A move that keeps the issue's
-- generation must still invalidate delivery credits rendered in its previous placement.
-- Credits without a placement mark were rendered before the first such move.
--
-- This migration carries no way back: old readers cannot distinguish deliveries
-- from two placements with the same run numbers.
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
