-- Delete the queued notices of <PROJECT> that tell a root's architect its tree has stopped, and clear those
-- roots' quiet-tree markers, so the earlier daemon tells the controller of each tree that is still quiet.
-- Replace <PROJECT> with the project key, with every daemon of the database stopped.
-- tree_stalled_notice_way_back_test.go runs this artifact over a store.
with dropped as (
  delete from outbox
    where kind = 'notice' and payload->>'kind' = 'tree-stalled'
      and split_part(issue, '-', 1) = '<PROJECT>'
  returning project, issue
)
update issues i set tree_stalled_told_at = null
  from dropped d where i.project = d.project and i.key = d.issue and i.key = i.tree;
