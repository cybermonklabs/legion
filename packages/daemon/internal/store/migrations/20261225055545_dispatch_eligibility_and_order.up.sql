-- dispatch_issues keeps what Dispatch judges, not the inputs the daemon judged them from:
-- `eligible` is Dispatch's own answer to whether the issue's blockers let it start (null until
-- Dispatch has reported it, which holds the issue), and `order_place` is the issue's place in
-- Dispatch's committed delivery-rank order. Dispatch commits that order whole, a project at a
-- time, so `dispatch_rank_orders` keeps the revision of the order each project's places come from,
-- and an older order, which a redelivery or a read racing an event can bring, changes nothing. The
-- daemon keeps no copy of an issue's blocker keys: the copied `blocked_by` lists are dropped here,
-- and the earlier release refills them from its boot listing. The blocker merge evidence and the
-- delivery-rank decision go with the reads that fed them. `issues.members_owed` goes too: a
-- re-admitted root waits in the line by its readmission generation until its own admission starts
-- its members, and no pass brings the members back before that.
--
-- Run the way back only when every daemon sharing the database rolls back past this release. The
-- earlier daemon refills the copied lists from its boot listing and reads a new rank decision.
--
-- begin;
-- alter table dispatch_issues drop column order_place;
-- drop table dispatch_rank_orders;
-- alter table issues add column members_owed boolean not null default false;
-- update issues set members_owed = true
--  where key = tree and generation > 1 and readmitted_generation = generation and status = 'todo' and phase = 'admitted'
--    and linger_until is null and released_for_wait_at is null and not exists (select 1 from slots where slots.issue = issues.key);
-- alter table dispatch_issues drop column eligible, drop column eligible_seq;
-- alter table dispatch_issues add column blockers text[] not null default '{}', add column blockers_seq bigint not null default 0 check (blockers_seq >= 0);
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

alter table dispatch_issues drop column blockers, drop column blockers_seq;
alter table dispatch_issues
  add column eligible boolean,
  add column eligible_seq bigint not null default 0 check (eligible_seq >= 0);
alter table dispatch_issues add column order_place integer check (order_place >= 0);
create table dispatch_rank_orders (
  project text primary key,
  revision bigint not null check (revision >= 0)
);

drop table if exists blocker_merge_acceptances;
drop table if exists blocker_merge_reads;
drop table if exists admission_rank;

alter table issues drop column members_owed;
