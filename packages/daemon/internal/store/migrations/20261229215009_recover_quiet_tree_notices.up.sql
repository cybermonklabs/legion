-- Recover quiet-tree notices lost when the admission-timer migration removed them.
-- The marker records enqueueing, so a marker without a queued row can mean that
-- the notice was delivered or that the migration deleted it. Reconsider each
-- affected quiet tree once so admission can tell its controller if it is still quiet.
-- A direct upgrade preserves the queued rows and records this version in the
-- retirement transaction. It has no lost notices to recover on a later boot.
-- Earlier timestamped migrations have already widened schema_version.version to bigint.
--
-- Drop pending quiet-tree notices before returning to a daemon that cannot read them.
-- Clear their markers so admission can reconsider them after a roll forward.
--
-- with dropped as (
--   delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'
--   returning project, issue
-- )
-- update issues i set tree_stalled_told_at = null
--   where exists (select 1 from dropped d where d.project = i.project and d.issue = i.key);

update issues i
   set tree_stalled_told_at = null
  from schema_version removed
 where removed.version = 20261228153529
   and i.key = i.tree
   and i.tree_stalled_told_at >= i.moved_at
   and i.tree_stalled_told_at <= removed.applied_at
   and not exists (
       select 1 from outbox o
        where o.project = i.project and o.issue = i.key
          and o.kind = 'controller_notice' and o.payload->>'kind' = 'tree-stalled'
   );
