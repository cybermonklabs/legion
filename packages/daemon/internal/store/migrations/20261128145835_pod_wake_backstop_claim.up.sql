-- 20261128145835_pod_wake_backstop_claim.up.sql — key open backstops by claim.
-- Backfill the claim token that the previous daemon derived from the issue and role.
-- Claims of the same role can have separate backstops. A backstop must name its claim.
--
-- Stop every daemon using the database before applying the way back.
-- The previous release requires one open backstop per role and writes no claim column.
-- The way back keeps the newest open backstop per role and discards the claim tokens.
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
update pod_wake_backstops set claim = 'legion-' || project || '-' || lower(issue) || '-' || role;
alter table pod_wake_backstops alter column claim drop default,
    add constraint pod_wake_backstops_claim_check check (claim <> '');
drop index pod_wake_backstops_open;
create unique index pod_wake_backstops_open_claim on pod_wake_backstops (project, issue, claim) where not fired;
