-- pgmigrate:non-transactional
-- 20270101054200_graph_nodes_plan_attributes.up.sql
--
-- A plan is found by what it holds: the document that an owner wrote it in, or the reference of a task.
-- The plans are about one node in a thousand, and the index holds no other, so a read names the kind
-- `plan` with its condition on the attributes.
--
-- A deployment can build it concurrently before the deploy that applies this migration. Where none
-- did, the background job builds it once a process serves, and no read needs it until the plans are
-- read from here. A changed definition gets an index of a new name, since `if not exists` keeps this
-- one as it is.
create index concurrently if not exists graph_nodes_plan_attributes on graph_nodes using gin (attributes jsonb_path_ops)
    where kind = 'plan';
