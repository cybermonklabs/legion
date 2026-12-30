-- Reader release: block schema 22 reads plan_task.workspace, where a task works, an enum of
-- "issue", "worktree" and "pod" with no default, and stages the creation of four elements:
-- plan_task.pull_request from 23, and plan_task.attests, plan_task.workspace and the issue-tree
-- form of plan_task.needs (issue_tree_creatable_since) from 24. Those three at 24 are
-- provisional: each moves to the writer raise that lands with the daemon that reads it, since an
-- older daemon ignores the attribute (workspace: it would put the task in a working copy it
-- chooses itself). Every unrelated schema raise must defer still-staged elements to its version
-- plus one. Every other element keeps its numbers, and none becomes creatable.
--
-- This file follows 20261222135742_graph_supertags_plan_task_needs, which reads at 21, and
-- 20261222135642_graph_supertags_plan_task_pull_request, which reads at 20, and requires both
-- to be applied first. It writes on the eight supertags every field those files left there,
-- ask's waits_on_person and plan_role's creatable_since 19 among them, and changes only the
-- version of each, from 21 to 22. It moves the creation those files staged at 22 to 23 and 24,
-- so version 22 creates none of them. The workspace attribute node follows plan_task/pull_request
-- at position 12. Its version sorts after both files, since it updates the attribute nodes they
-- create (plan_task/pull_request and plan_task/attests) and the field they add to plan_task/needs,
-- and the runner applies missing versions in numeric order.
--
-- Bounded writes only: one new attribute node, literal tuples, primary-key updates to the whole
-- attributes of the eight type nodes and to one field of three attribute nodes. No existing
-- application row is read or rewritten. The updates take row locks on those schema nodes, which
-- no route or command writes; reads continue.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema cover the stored result.
-- This post-backfill migration runs once, not in the pre-backfill repeatability list. Its node
-- insert makes the attribute node live again over the gone one its .down.sql leaves (on conflict,
-- as 20261113230000_graph_supertags_check_ci_check's does), since the store deletes no node, so a
-- later boot applies it again after the way back.
--
-- Rolling deploy and rollback: a build of 19, 20 or 21 installs this store's schema at its own
-- version and filters out what it does not read (pmdoc.Install, asOfVersion). It reads and
-- writes every document that holds none of that, and refuses one that holds it with
-- DOC_NEWER_CONTENT. No build before 23 creates pull_request, and none before 24 creates
-- attests, workspace or an issue-tree need, outside a test process, so no document a deployment
-- serves holds one before then. The way back is this migration's .down.sql, which leaves the
-- schema a reader reads as 20261222135742 left it, appending tuples and deleting none, run with a
-- delete of this version from schema_migrations in one transaction; a rollback of the image alone
-- also serves, since a build of 21 filters out what it does not read. One transaction publishes
-- the new schema at commit. All tuples retain history, use sentinel source_event 0 and this
-- migration's writer; now() orders them after earlier migrations. Its attribute node writes and the
-- attribute_of tuple mark every ask's kept backlink count stale (the triggers of 20261221015408
-- and 20261221015409), so each ask read counts its backlinks live until the kept-counts worker
-- recounts it.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/workspace', 'attribute', 'project', 'live',
        '{"kind":"enum","choices":["issue","worktree","pod"],"since":22,"creatable_since":24,"name":"workspace","store_name":"workspace","position":12}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb, 0)
on conflict (kind, id) do update set
  supertag = excluded.supertag,
  visibility = excluded.visibility,
  state = excluded.state,
  attributes = excluded.attributes,
  source_event = excluded.source_event;

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/workspace','state','value','live',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','visibility','value','project',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','attribute_of','supertag','plan_task',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','kind','value','enum',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','choices','value','["issue", "worktree", "pod"]',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','since','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','name','value','workspace',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','store_name','value','workspace',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/workspace','position','value','12',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);

update graph_nodes
set attributes = jsonb_set(attributes, '{creatable_since}', '23'::jsonb)
where kind = 'attribute' and id = 'plan_task/pull_request';

update graph_nodes
set attributes = jsonb_set(attributes, '{creatable_since}', '24'::jsonb)
where kind = 'attribute' and id = 'plan_task/attests';

update graph_nodes
set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '24'::jsonb)
where kind = 'attribute' and id = 'plan_task/needs';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute','plan_task/pull_request','creatable_since','value','23',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/attests','creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('attribute','plan_task/needs','issue_tree_creatable_since','value','24',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+ bullet_list?","render":"host","version":22,"position":1,"waits_on_person":true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":2,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":3,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":4,"since":3,"creatable_since":3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":5,"since":12,"creatable_since":15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type":true,"content":"paragraph+","render":"host","version":22,"position":6,"since":12,"creatable_since":15,"parents":["decision","ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type":true,"content":"block+","render":"host","version":22,"position":7,"since":13,"creatable_since":19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag','callout','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','ask','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','requirement','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_task','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','check','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','decision','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','reading','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true),
       ('supertag','plan_role','version','value','22',now(),'{"kind":"system","id":"block-schema-plan-task-workspace"}'::jsonb,0,null,true);
