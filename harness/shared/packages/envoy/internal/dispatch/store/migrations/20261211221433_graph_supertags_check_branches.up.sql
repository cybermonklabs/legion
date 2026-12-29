-- 20261211221433_graph_supertags_check_branches.up.sql
--
-- The block schema moves from version 17 to 18. `pmdoc/schema/blocks.json` declares version 18,
-- the version of the release that reads `check.branches`, which names the branches whose pull
-- requests a `before_merge` check compares with. It is a string read from version 18 and created
-- from version 19: this release reads it and a later release creates it. It has no default.
--
-- The raise keeps uncreatable the elements version 18 stages: the type `plan_role`, read from
-- version 13, `check`'s attribute `ci_repo`, read from version 14, and `plan_task`'s attribute
-- `issue`, read from version 17, which 20261211210457_graph_supertags_plan_task_issue left created
-- from version 18. A raise of the version by a change that is not an element's writer sets that
-- element's `creatable_since` to the new version plus one where it stands at the new version or
-- below, and this release writes none of them: the file creates each from version 19. This
-- migration moves the `creatable_since` of the type node `plan_role` and of the attribute nodes
-- `check/ci_repo` and `plan_task/issue` from 18 to 19 and leaves their `since` as it was: a store
-- at version 18 whose nodes kept 18 would have every build of this release create them.
-- `plan_role`'s attributes `type` and `model` carry no element versions and follow their type, so
-- their nodes stay as 20261201075933 wrote them. `decision`, `reading`, `decision`'s eight
-- attributes (`uncertainty`, `uncertainty_reason`, `shaped`, `from_ask`, `replaced`, `decided_by`,
-- `kept_by` and `kept_text_sum`) and `ask`'s `shaped` are created from version 15, the release that
-- writes them (20261201193844), and `plan_task`'s `size`, `skills` and `docs` from version 16, the
-- release that writes them (20261210181500). Both are below this version, so the rule moves none
-- of them: the type nodes `decision` and `reading` keep the `creatable_since` 15 that
-- 20261211210457 left on them, and this migration writes none of those twelve attribute nodes.
-- Version 18 makes nothing creatable.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 18
-- installs version 17, which does not read `branches`. Every block type's supertag node carries the
-- version of the schema the store holds, and the schema the nodes build takes the highest of them,
-- so each of the eight block types goes to 18, not one alone; requireEveryBlockTypeCarriesVersion
-- in cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version
-- served, the highest, would not show it.
--
-- This migration requires 20261211210457_graph_supertags_plan_task_issue applied first, for the
-- order of the versions and the waiting type. That migration moves the eight block types from 16
-- to 17 and the `creatable_since` of `plan_role` and of `check/ci_repo` from 17 to 18, adds
-- `plan_task/issue` created from 18, and keeps on `ask` the `waits_on_person: true` that
-- 20261203111020_graph_supertags_ask_waits_on_person added. This migration moves the eight from 17
-- to 18, keeping the whole attributes that migration left, including `ask`'s waiting flag. Run
-- before it, it would leave version 18 only for that migration to write 17 over it. It sorts above
-- 20261211210457, so the runner, which applies pending migrations in ascending order, runs it after
-- that one on every store. No migration between 20261211210457 and this one writes a type node.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
--
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this file
-- over a backfilled store with the rest of the pending migrations and checks the resulting
-- schema, node values and tuples.
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it after
-- 20261201075933, 20261201081635 and 20261201193844 over a backfilled store of the release before
-- 20261201075933, and TestThePlanTaskBumpInstallsFromTheStore applies it after 20261210181500 over
-- a backfilled store of the release before 20261210181500.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the ten nodes
-- they name, and the insert of the attribute node takes ROW EXCLUSIVE on graph_nodes too; the
-- inserts of the tuples take ROW EXCLUSIVE on graph_tuples. None blocks a read, and no route or
-- command writes a type or attribute node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12 to 17 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A build
-- of version 17 or earlier leaves `branches` out, so it reads a document that holds it as a
-- document it does not know (409 DOC_NEWER_CONTENT); no build creates it before version 19, this
-- one included, so only a build of version 19 or later can introduce it. None of them creates
-- `plan_role`, `ci_repo` or `issue`, whose `creatable_since` is 19. The way back is the image
-- alone, and the store stays at version 18: a build of version 12 to 17 leaves a version
-- schema_migrations records and it has no file of as it is (pgmigrate.Reconcile) and installs the
-- store's schema at its own version, as above. A later return to this release finds the migration
-- recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) fails on the insert of `check/branches`,
-- whose primary key the first run took, and applies nothing. Every row carries now(), the start of
-- the runner's transaction, so each node's newest `version` and `creatable_since` tuples order
-- after the ones 20261211210457 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's
-- tuples by `at` first); the `source_event` sentinel 0, since the migration records no event; and a
-- writer of its own, so a reader of the store can tell its rows from the seed's and from the
-- earlier type migrations'. graph_tuples_once and graph_tuples_value_once leave out the rows of
-- source_event 0, and no other migration writes the node `check/branches`.

-- The attribute. `check/branches` is a string, read from version 18 and created from version 19,
-- placed after `ci_repo`, and its node's tuples state each value it carries.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/branches', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 18, "creatable_since": 19, "name": "branches", "store_name": "branches", "position": 9}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'position', 'value', '9', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'since', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'store_name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);

-- The version. Each update sets the node's whole attributes to a literal: what 20261211210457
-- left on it, with the version at 18 in place of 17, on `ask` the `waits_on_person` flag
-- 20261203111020 added and 20261211210457 kept, and on `plan_role` its `creatable_since` at 19 in
-- place of 18. `decision` and `reading` keep the `creatable_since` 15 that 20261211210457 left
-- on them. Nothing but a migration writes a type node, so that is what each holds, and this
-- rewrites nothing but those values. No two carry the same value, so each
-- is a statement of its own. A supertag that declares no block type carries no version and is
-- left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 18, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 7, "since": 13, "creatable_since": 19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attributes. The attribute nodes `check/ci_repo` and `plan_task/issue` are each set to
-- their whole attributes as a literal: what 20261211210457 left on them, their `creatable_since`
-- at 19 in place of 18. Nothing but a migration writes an attribute node, so that is what each
-- holds, and this rewrites nothing but `creatable_since`; `check/ci_repo` keeps the `made_at` and
-- `made_by` 20261201081635 gave it, and `plan_task/issue` those 20261211210457 gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 19, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

update graph_nodes
set attributes = '{"kind": "issue", "since": 17, "creatable_since": 19, "name": "issue", "store_name": "issue", "position": 9}'::jsonb
where kind = 'attribute' and id = 'plan_task/issue';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 18 its row now carries, the newest
-- `creatable_since` tuples of `plan_role`, `check/ci_repo` and `plan_task/issue` are the 19 their
-- rows carry, and the earlier ones stay in each node's history. The tuples carry this migration's
-- writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/issue', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);
