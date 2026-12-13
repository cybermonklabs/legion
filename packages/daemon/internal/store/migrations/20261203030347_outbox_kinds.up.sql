-- 20261203030347_outbox_kinds.up.sql — the outbox's kinds as the rows of a table, outbox_kinds,
-- which a foreign key from outbox.kind refers to, in place of the check outbox_kind_check.
--
-- The check was one list. Each migration that added an outbox kind wrote it again whole, so two
-- pull requests that each added a kind changed the same lines and conflicted, and a migration of a
-- lower version that ran later, since Migrate applies every unrecorded migration in version order,
-- put back its older list, which refused each kind added after it. The table holds one row for each
-- kind, so a later migration that adds a kind inserts its one row (insert into outbox_kinds (kind)
-- values ('<kind>') on conflict do nothing) and rewrites nothing: two such migrations change no
-- line in common and run in either order. A test of internal/store/migrations refuses each
-- migration, of any version, whose statements write outbox_kind_check, but this one and the
-- thirty-three that wrote it before it, up to 20261202072600_task_copies, so none that lands later,
-- however low its version, puts back a list.
--
-- The table's rows are the forty-one kinds of the check 20261202072600_task_copies wrote, in its
-- order, which is every kind a row the outbox holds can carry, so the foreign key, which checks
-- every row of the outbox as it is added, keeps them all. It refuses a row of a kind the table
-- does not hold with SQLSTATE 23503, where the check refused one it did not name with 23514.
--
-- There is no down file. This directory keeps none, so the way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the earlier image is pinned, through psql '<postgres_dsn>' -X -v
-- ON_ERROR_STOP=1. It drops the foreign key, writes outbox_kind_check again from the table's rows
-- through dynamic SQL, so the check admits exactly the kinds the table holds, one a later
-- migration inserted among them, drops the table, and deletes this migration's schema_version
-- row, so the roll forward applies this file again. A rollback past an older migration whose way
-- back writes outbox_kind_check, 20261202072600_task_copies, 20261201223438_merged_new_work,
-- 20261201223437_done_by_checks or 20261129041016_drop_merge_holds, runs this transaction before
-- the way back of that migration: the ways back of a rollback run newest first, and each of theirs
-- writes the check again, so run while this version stayed recorded, it would leave the database
-- with the check and the foreign key together. The roll forward inserts this file's forty-one
-- kinds, plus force_start_publish whenever 20261208121431_force_start_decisions remains installed
-- (whose table, kind and version survive rollbacks without deleting decisions), so a later
-- migration that inserts a kind and does roll back its version must run its way back before this
-- one: it deletes queued rows of that kind first, since the foreign key refuses deleting a kind a
-- row still carries, then that kind's row of outbox_kinds and its version row so the roll forward
-- inserts it again. Each statement of the transaction runs again with no error.
--
-- begin;
-- alter table outbox drop constraint if exists outbox_kind_fkey;
-- do $$ begin
--   if to_regclass('outbox_kinds') is not null then
--     alter table outbox drop constraint if exists outbox_kind_check;
--     execute format('alter table outbox add constraint outbox_kind_check check (kind in (%s))',
--       (select string_agg(quote_literal(kind), ', ' order by kind) from outbox_kinds));
--   end if;
-- end $$;
-- drop table if exists outbox_kinds;
-- delete from schema_version where version = 20261203030347;
-- commit;
create table outbox_kinds (
  kind text primary key
);

insert into outbox_kinds (kind) values
  ('dispatch_status'), ('dispatch_message'), ('notice'), ('controller_notice'), ('supervise'),
  ('gate_seed'), ('linger_close'), ('workspace_remove'), ('issue_branch'), ('issue_suspend'),
  ('check_wake'), ('check_look'), ('check_bound'), ('role_message'), ('phase_ended'),
  ('issue_bundle'), ('issue_release'), ('gated_steps_publish'), ('claim_release'), ('hook_prompt'),
  ('design_gates_publish'), ('update_ask'), ('merge_queue_read'), ('merge_queue_removal'),
  ('role_holders_publish'), ('step_record'), ('plan_record'), ('conflict_confirm'),
  ('merge_forward'), ('design_changes'), ('pending_basis_seed'), ('reparent_seed'),
  ('state_change'), ('state_admission'), ('state_boot'), ('retro_bound'),
  ('project_controller_publish'), ('close_read'), ('close_wait_publish'), ('merge_read'),
  ('task_branch');

-- Preserve force_start_publish on reapplication when 20261208121431_force_start_decisions
-- remains installed (its immutable table, kind and version row intentionally survive rollbacks,
-- even when no force_start_publish row is queued). On a fresh store migrating in order,
-- 20261208121431 is not yet installed here and inserts the kind itself later.
insert into outbox_kinds (kind)
select 'force_start_publish'
where exists (select 1 from schema_version where version = 20261208121431)
   or to_regclass('force_start_decisions') is not null
on conflict do nothing;

alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_fkey foreign key (kind) references outbox_kinds (kind);
