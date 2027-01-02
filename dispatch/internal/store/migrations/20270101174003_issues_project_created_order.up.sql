-- pgmigrate:non-transactional
-- 20270101174003_issues_project_created_order.up.sql
--
-- The index behind a page of one project's issues in the order in which they were made
-- (GET /api/v2/projects/{key}/issues with sort=created): an equality on project_key, then created_at and
-- key, the key term in the C collation as in issues_created_order (20270101174002).
--
-- Built `concurrently`, and owed on a large table, for the reasons that 20270101174002 gives.
create index concurrently if not exists issues_project_created_order
    on issues (project_key, created_at, key collate "C");
