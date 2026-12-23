alter table engine_issues add column architect_authority_epoch bigint not null default 0
    check (architect_authority_epoch >= 0);
alter table session_attempts add column authority_epoch bigint not null default 0
    check (authority_epoch >= 0);
create unique index session_attempts_authority_epoch on session_attempts (issue_key, authority_epoch)
    where authority_epoch > 0;
