-- Recover quiet-tree notices lost when the admission-timer migration removed them.
-- The marker records enqueueing, so a marker without a queued row can mean that
-- the notice was delivered or that the migration deleted it. Reconsider each
-- affected quiet tree once so admission can tell its controller if it is still quiet.
--
-- This migration carries no way back.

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
