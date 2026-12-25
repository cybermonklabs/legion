-- 20261128145835_pod_wake_backstop_claim.up.sql — key open backstops by role and claim.
-- An empty claim is the role's own token. Existing rows take the empty default, as do new rows
-- from a daemon of the previous release that still arms backstops on this database.
-- The index keeps those rows apart by role and lets a role have a separate backstop for each
-- claim it holds.
--
-- Stop every daemon using the database before applying the way back.
-- The previous release requires one open backstop per role and writes no claim column.
-- The way back keeps the newest open backstop per role and discards the claim tokens.
-- Run it in its place among the ways back the store's recorded application order determines
-- ("The ways back a rollback runs" in docs/kubernetes/the-ways-back-a-rollback-runs.md), only where recorded and absent from
-- the destination release.
--
-- begin;
-- delete from pod_wake_backstops b where not b.fired and exists (
--     select 1 from pod_wake_backstops n where not n.fired
--       and n.project = b.project and n.issue = b.issue and n.role = b.role and n.id > b.id);
-- drop index if exists pod_wake_backstops_open_claim;
-- drop index if exists pod_wake_backstops_open;
-- create unique index pod_wake_backstops_open on pod_wake_backstops (project, issue, role) where not fired;
-- alter table pod_wake_backstops drop column if exists claim;
-- delete from schema_version where version = 20261128145835;
-- commit;
alter table pod_wake_backstops add column claim text not null default '';
drop index pod_wake_backstops_open;
create unique index pod_wake_backstops_open_claim on pod_wake_backstops (project, issue, role, claim) where not fired;
