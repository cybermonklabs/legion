-- 20261225235820_github_read_rows_removed.up.sql — the daemon reads no GitHub to decide its
-- workflow, so the rows and tables of the deleted readers go.
--
-- Ten outbox kinds have no executor and no Go constant: merge_queue_read, merge_queue_removal,
-- conflict_confirm, close_read, close_wait_publish, merge_read, forward_merge_read,
-- task_attestation_read, pull_request_link_read and pull_request_branch_read. Their queued rows are
-- deleted; such a row would never run again, and record.DecodeOutboxPayload refuses its kind.
-- outbox_project_kind_due names task_attestation_read in its predicate
-- (20261224031758_task_preparation_removed), so the index is cut again without it.
--
-- The review routes still need review_assignments and submitted_reviews for existing clients.
-- blocker_merge_reads and blocker_merge_acceptances (20261222161319_blocker_merge_reads)
-- cached a blocker's GitHub evidence and the acceptances it supported.
-- pull_requests.forward_read
-- (20261208190641_forward_merge_read) held the newest forward-merge observation and its answer,
-- which nothing writes and nothing reads.
--
-- close_reads and the thirteen issues columns of the merge snapshot, the close wait, the slot
-- binding and the next change's start stand: live code reads or writes each one.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped and before the earlier image is pinned, in a rollback to a release that does not
-- hold this migration, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1,
-- in its place among the ways back of the rollback ("The ways back a rollback runs" in
-- docs/kubernetes/the-ways-back-a-rollback-runs.md).
-- docs/kubernetes/reaching-the-daemons-database-by-hand.md gives the password file and the
-- password-free URL.
-- It restores the index predicate of the release before, the two blocker tables empty and
-- forward_read null on every row. The earlier release reads deleted evidence as work it has
-- not done yet.
-- It deletes this migration's schema_version row, so a roll forward runs it again. Each statement
-- runs again with no error.
--
-- begin;
-- drop index outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- create table if not exists blocker_merge_reads (
--   project text not null,
--   issue text not null,
--   dispatch_seq bigint not null,
--   read_at timestamptz not null,
--   evidence jsonb not null,
--   primary key (project, issue));
-- create table if not exists blocker_merge_acceptances (
--   dependent text not null,
--   blocker text not null,
--   generation bigint not null,
--   kind text not null check (kind in ('merge', 'done')),
--   reopen_seen_at timestamptz check (kind = 'done' or reopen_seen_at is null),
--   primary key (dependent, blocker));
-- drop trigger if exists blocker_merge_acceptances_tree_fence on blocker_merge_acceptances;
-- create trigger blocker_merge_acceptances_tree_fence after insert or update or delete on blocker_merge_acceptances
--   for each row execute function legion_tree_fence('issue', 'dependent');
-- drop trigger if exists blocker_merge_acceptances_truncate_fence on blocker_merge_acceptances;
-- create trigger blocker_merge_acceptances_truncate_fence before truncate on blocker_merge_acceptances
--   for each statement execute function legion_tree_fence();
-- alter table pull_requests add column if not exists forward_read jsonb;
-- alter table submitted_reviews drop column if exists assigned;
-- delete from schema_version where version = 20261225235820;
-- commit;

delete from outbox where kind in ('merge_queue_read', 'merge_queue_removal', 'conflict_confirm',
  'close_read', 'close_wait_publish', 'merge_read', 'forward_merge_read', 'task_attestation_read',
  'pull_request_link_read', 'pull_request_branch_read');

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due', 'core_point');

drop table if exists blocker_merge_acceptances;
drop table if exists blocker_merge_reads;

alter table pull_requests drop column if exists forward_read;

alter table submitted_reviews add column if not exists assigned boolean not null default false;
