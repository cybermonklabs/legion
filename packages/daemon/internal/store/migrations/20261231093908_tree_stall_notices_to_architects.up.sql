-- 20261231093908_tree_stall_notices_to_architects.up.sql — the notice that a running tree has stopped goes to the
-- root's architect, not to the controller. Delete each queued controller notice of that kind and clear its root's
-- marker, so the next admission pass tells the root's architect if the tree is still quiet.
--
-- An earlier daemon cannot decode a tree-stalled notice for an architect, and one such row on retry backoff makes
-- its state read fail for the whole project. So the way back deletes the queued architect notices of that kind and
-- clears their roots' markers, so that the earlier daemon reconsiders each tree and tells its controller. Stop every
-- daemon sharing the database before running it. Each statement runs again with no error.
--
-- begin;
-- with dropped as (
--   delete from outbox where kind = 'notice' and payload->>'kind' = 'tree-stalled'
--   returning project, issue
-- )
-- update issues i set tree_stalled_told_at = null
--   where exists (select 1 from dropped d where d.project = i.project and d.issue = i.key);
-- delete from schema_version where version = 20261231093908;
-- commit;

with dropped as (
  delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'
  returning project, issue
)
update issues i set tree_stalled_told_at = null
  where exists (select 1 from dropped d where d.project = i.project and d.issue = i.key);
