-- 20261206050310_gate_run.up.sql — the design news of an issue under a gate root counts on that
-- root's gate run, issues.tree_generation, so a next change of the gate root, which raises the
-- root's own generation alone, ends no run of the news its members or its architect were told.
--
-- This release stores no tree (dispatch://INFRA-4730), so issues.tree_generation is each issue's
-- own gate run: PutIssue writes it from the record (record.Issue.TreeRun), a new run of the issue
-- raises it with its generation, and a next change of the issue leaves it
-- (workflow.Engine.StartNextChange). The architect of an issue that holds its own design gate
-- serves that run (record.Issue.ArchitectGeneration), as 20261204000400_tree_run has the tree
-- root's architect serve the tree's run. design_news_counts, as 20261122154645_issue_facts wrote
-- it, counted an item while its issue's generation and its gate root's generation held the
-- generations the item was rendered at. It now takes the item's audience and reads the root's
-- tree_generation, which the daemon renders into each item (DeliveryNewsItem.TreeGeneration), and
-- for an item told to the gate root's own architect on the root itself it reads the root's
-- tree_generation as the issue's run too, since the daemon renders that item at the gate's run
-- (daemon's newsRun), as 20261204000400_tree_run's design_news_current does for a tree root's
-- architect. An item rendered by a daemon before this one named the generations of its issue and
-- root, which equal their tree_generation on every row this release wrote and on every row
-- 20261204000400_tree_run set, so no item counted before counts for nothing after.
-- design_news_credits_under and design_news_openings_under are written again to pass the audience,
-- and the four-argument design_news_counts is dropped, so no reader judges an item by the old rule.
--
-- This version is the newest of this release and stands above 20261205174728_release_cyber_policy_holds,
-- main's newest migration when this one was stamped, and above
-- 20261204000500_stacked_merge_snapshots and 20261204000400_tree_run. So a database main migrated
-- reports a new schema version once this file runs, and the first boot announces it, so Dispatch
-- reads the daemon whole and sees the tree the Dispatch chain gives instead of the one the daemon
-- stored (record.ObservedTrees, INFRA-3320 R22). Both orders end in the same schema: a fresh
-- database applies this file after 20261204000400_tree_run, 20261204000500_stacked_merge_snapshots
-- and 20261205174728_release_cyber_policy_holds, and a database a release with those three
-- migrated applies this release's older-numbered migrations and then this one.
--
-- There is no down file. To roll back the whole database, run the last paragraph of this header
-- with every daemon of the database stopped, before any older migration's way back. It writes
-- design_news_counts, design_news_credits_under and design_news_openings_under back as
-- 20261122154645_issue_facts wrote them, drops the five-argument design_news_counts and deletes
-- this version's record, so a roll forward applies the file again. Each statement runs again with
-- no error.
--
-- begin;
-- create or replace function design_news_counts(told_issue text, told_generation bigint, told_root text, told_root_generation bigint)
--   returns boolean language sql stable as $$
--   select exists (select 1 from issues owner, issues root
--     where owner.key = told_issue and owner.generation = told_generation
--       and root.key = told_root and root.generation = told_root_generation)
-- $$;
-- create or replace function design_news_credits_under(carried jsonb, under text)
--   returns table (issue text, audience text, agent text, link jsonb, root text) language sql stable as $$
--   select item.issue, item.audience, item.agent, jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to"), item.root
--   from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
--     as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint, root text)
--   where (under is null or item.root = under) and design_news_counts(item.issue, item.generation, item.root, item.tree_generation)
-- $$;
-- create or replace function design_news_openings_under(carried jsonb, under text)
--   returns table (issue text, audience text, agent text, seq integer, root text) language sql stable as $$
--   select opened.issue, opened.audience, opened.agent, opened.seq, opened.root
--   from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
--     as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint, root text)
--   where not coalesce(opened.closed, false) and (under is null or opened.root = under)
--     and design_news_counts(opened.issue, opened.generation, opened.root, opened.tree_generation)
-- $$;
-- drop function if exists design_news_counts(text, text, bigint, text, bigint);
-- delete from schema_version where version = 20261206050310;
-- commit;

-- design_news_counts is the one rule of which news of a delivery's copy still counts: an item or
-- an opening rendered for told_issue's told_audience at told_generation, under the gate root
-- told_root whose gate run stood at told_root_generation, counts only while the record holds the
-- root at that gate run and the issue at that generation, or, for the root's own architect told on
-- the root itself, the root at that gate run as the issue's run as well.
create function design_news_counts(told_issue text, told_audience text, told_generation bigint, told_root text, told_root_generation bigint)
  returns boolean language sql stable as $$
  select exists (select 1 from issues owner, issues root
    where owner.key = told_issue
      and case when told_audience = 'architect' and owner.key = told_root then owner.tree_generation else owner.generation end = told_generation
      and root.key = told_root and root.tree_generation = told_root_generation)
$$;

-- design_news_credits_under and design_news_openings_under are 20261122154645_issue_facts's readings
-- of a delivery's copy, each item and opening read on the rule above with its audience.
create or replace function design_news_credits_under(carried jsonb, under text)
  returns table (issue text, audience text, agent text, link jsonb, root text) language sql stable as $$
  select item.issue, item.audience, item.agent, jsonb_build_object('step', item.step, 'from', item."from", 'to', item."to"), item.root
  from jsonb_to_recordset(coalesce(carried -> 'items', '[]'::jsonb))
    as item (issue text, audience text, agent text, step text, "from" int, "to" int, generation bigint, tree_generation bigint, root text)
  where (under is null or item.root = under) and design_news_counts(item.issue, item.audience, item.generation, item.root, item.tree_generation)
$$;

create or replace function design_news_openings_under(carried jsonb, under text)
  returns table (issue text, audience text, agent text, seq integer, root text) language sql stable as $$
  select opened.issue, opened.audience, opened.agent, opened.seq, opened.root
  from jsonb_to_recordset(coalesce(carried -> 'openings', '[]'::jsonb))
    as opened (issue text, audience text, agent text, seq int, closed boolean, generation bigint, tree_generation bigint, root text)
  where not coalesce(opened.closed, false) and (under is null or opened.root = under)
    and design_news_counts(opened.issue, opened.audience, opened.generation, opened.root, opened.tree_generation)
$$;

drop function design_news_counts(text, bigint, text, bigint);
