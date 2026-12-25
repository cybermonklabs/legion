-- dispatch_issues keeps what Dispatch judges, not the inputs the daemon judged them from: `unmet` is
-- the list of blockers Dispatch reports unfinished (null until Dispatch has reported it, which holds
-- the issue), and `order_place` is the issue's place in Dispatch's committed delivery-rank order at
-- `order_revision`. The copied `blocked_by` lists are dropped here and refilled from the boot
-- listing. The blocker merge evidence and the delivery-rank decision go with the reads that fed them.
--
-- Run the way back only when every daemon sharing the database rolls back past this release. The
-- earlier daemon refills the copied lists from its boot listing and reads a new rank decision.
--
-- begin;
-- alter table dispatch_issues drop column order_place, drop column order_revision;
-- update dispatch_issues set unmet = '{}' where unmet is null;
-- alter table dispatch_issues rename column unmet to blockers;
-- alter table dispatch_issues rename column unmet_seq to blockers_seq;
-- alter table dispatch_issues alter column blockers set default '{}', alter column blockers set not null;
-- update dispatch_issues set blockers_seq = 0;
-- insert into dispatch_issue_refills (project) select distinct project from dispatch_issues where project <> ''
--   on conflict (project) do update set refilled_at = null;
-- create table admission_rank (project text primary key, decision jsonb, unread jsonb, updated_at timestamptz not null default now());
-- create table blocker_merge_reads (project text not null, issue text not null, dispatch_seq bigint not null,
--   read_at timestamptz not null, evidence jsonb not null, primary key (project, issue));
-- create table blocker_merge_acceptances (dependent text not null, blocker text not null, generation bigint not null,
--   kind text not null check (kind in ('merge', 'done')), reopen_seen_at timestamptz check (kind = 'done' or reopen_seen_at is null),
--   primary key (dependent, blocker));
-- create trigger blocker_merge_acceptances_tree_fence after insert or update or delete on blocker_merge_acceptances
--   for each row execute function legion_tree_fence('issue', 'dependent');
-- create trigger blocker_merge_acceptances_truncate_fence before truncate on blocker_merge_acceptances
--   for each statement execute function legion_tree_fence();
-- delete from schema_version where version = 20261225055545;
-- commit;

alter table dispatch_issues rename column blockers to unmet;
alter table dispatch_issues rename column blockers_seq to unmet_seq;
alter table dispatch_issues alter column unmet drop not null, alter column unmet drop default;
update dispatch_issues set unmet = null, unmet_seq = 0;
alter table dispatch_issues
  add column order_place integer check (order_place >= 0),
  add column order_revision bigint not null default 0 check (order_revision >= 0);

drop table if exists blocker_merge_acceptances;
drop table if exists blocker_merge_reads;
drop table if exists admission_rank;
