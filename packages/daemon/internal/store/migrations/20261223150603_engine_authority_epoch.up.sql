-- End architect sessions before this rollback so an old launch does not keep
-- acting on a discarded local authority projection.
--
-- begin;
-- drop index if exists session_attempts_authority_epoch;
-- alter table session_attempts drop column if exists authority_epoch;
-- alter table engine_issues drop column if exists architect_authority_epoch;
-- delete from schema_version where version = 20261223150603;
-- commit;

alter table engine_issues add column architect_authority_epoch bigint not null default 0
    check (architect_authority_epoch >= 0);
alter table session_attempts add column authority_epoch bigint not null default 0
    check (authority_epoch >= 0);
create unique index session_attempts_authority_epoch on session_attempts (issue_key, authority_epoch)
    where authority_epoch > 0;
