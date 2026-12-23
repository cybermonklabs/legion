-- Keep GitHub's draft flag and observation clock apart from the run's review state,
-- so a linked draft holds the close without holding the round that merges other pull requests.
-- draft_changed_at is the daemon's own clock when it recorded the flag's last change, which a
-- merge-state read, timed by the same clock, is ordered against.
-- Rows already written default to ready; the boot reads each running issue's links again.
-- With the daemon stopped, the way back is this transaction:
--
-- begin;
-- alter table pull_requests drop column if exists draft_changed_at, drop column if exists draft_at, drop column if exists draft;
-- delete from schema_version where version = 20261212225005;
-- commit;
alter table pull_requests add column draft boolean not null default false, add column draft_at timestamptz,
  add column draft_changed_at timestamptz;
