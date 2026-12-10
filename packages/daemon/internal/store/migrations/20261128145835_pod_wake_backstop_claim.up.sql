-- 20261128145835_pod_wake_backstop_claim.up.sql — key open backstops by role and claim.
-- An empty claim is the role's own token. Existing rows take the empty default, as do new rows
-- from a daemon of the previous release that still arms backstops on this database.
-- The index keeps those rows apart by role and lets a role have a separate backstop for each
-- claim it holds.
--
-- Stop every daemon using the database before applying the way back.
-- The previous release requires one open backstop per role and writes no claim column.
-- The way back keeps the newest open backstop per role and discards the claim tokens.
-- First follow docs/rollbacks/20261207052831_step_runs.md#release-rollback-order, from
-- 20261210084214_legacy_reviewer_runs through 20261204062900_join_wait, then the newer main
-- releases' ways back. Run each only where recorded and absent from the destination release.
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
