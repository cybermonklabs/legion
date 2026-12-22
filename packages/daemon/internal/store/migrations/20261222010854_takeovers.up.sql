-- The earlier daemon cannot honor a transferred manager or recover a pending takeover.
-- Stop the daemons before running the way back. If it refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from take_ins where kind = 'takeover' and state in ('pending', 'taken')) then
--     raise exception 'cannot roll back while a takeover is pending or after one has transferred management';
--   end if;
-- end $$;
-- delete from take_ins where kind = 'takeover';
-- drop table issue_managers, takeover_acknowledgements;
-- alter table take_ins alter column parent set not null, drop column kind, drop column revision, drop column acknowledged;
-- delete from schema_version where version = 20261222010854;
-- commit;
alter table take_ins
    add column kind text not null default 'take_in' check (kind in ('take_in', 'takeover')),
    add column revision bigint not null default 0,
    add column acknowledged text[] not null default '{}',
    alter column parent drop not null;

create table takeover_acknowledgements (
    operation uuid not null,
    session text not null,
    issue text not null,
    tree text not null,
    parent text not null default '',
    revision bigint not null,
    primary key (operation, session)
);

create table issue_managers (
    issue text primary key,
    tree text not null,
    parent text not null default '',
    ending_session text not null default '',
    operation uuid not null
);
