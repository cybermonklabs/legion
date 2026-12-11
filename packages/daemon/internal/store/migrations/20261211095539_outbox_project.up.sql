-- The outbox is shared by projects. Store the Dispatch project key on each row so
-- project-scoped reads can use the project and kind index. The generated value
-- includes bare project keys as well as issue keys.
--
-- Adding the stored column rewrites the table under an exclusive lock. Stop every
-- daemon sharing the database before running the way back, and run it before
-- starting an earlier release. The earlier release does not read the column.
--
-- begin;
-- drop index if exists outbox_project_kind;
-- alter table outbox drop column if exists project;
-- delete from schema_version where version = 20261211095539;
-- commit;
alter table outbox add column if not exists project text generated always as (split_part(issue, '-', 1)) stored;
create index if not exists outbox_project_kind on outbox (project, kind);
