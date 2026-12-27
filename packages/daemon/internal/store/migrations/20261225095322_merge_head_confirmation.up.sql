-- Record whether GitHub confirmed the final head of a merged pull request.
-- Existing heads have no recorded confirmation. Remove the flags before an older
-- daemon writes heads without maintaining them. The rollback keeps the heads and commits.
--
-- begin;
-- alter table pull_requests drop column head_confirmed;
-- alter table issues drop column merge_head_confirmed;
-- delete from schema_version where version = 20261225095322;
-- commit;
alter table issues add column merge_head_confirmed boolean not null default false;
alter table pull_requests add column head_confirmed boolean not null default false;
