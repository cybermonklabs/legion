-- The earlier daemon cannot honor a transferred manager or recover a pending takeover.
-- The outbox holds rows for every project that shares the database. Stop every daemon that
-- uses it before running this migration or its way back. Restart all of them on the same
-- release. If the way back refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from take_ins where kind = 'takeover' and state in ('pending', 'taken')) then
--     raise exception 'cannot roll back while a takeover is pending or after one has transferred management';
--   end if;
-- end $$;
-- update outbox set payload = jsonb_set(payload, '{op}', '"suspend"')
--   where kind = 'supervise' and payload->>'op' = 'tree_linger_suspend';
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
    managed_away boolean not null default false,
    ending_session text not null default '',
    operation uuid not null
);

create index issue_managers_tree on issue_managers (tree);

-- Prior releases identify a queued linger suspension only by the writer's reason text.
update outbox set payload = jsonb_set(payload, '{op}', '"tree_linger_suspend"')
    where kind = 'supervise' and payload->>'op' = 'suspend'
      and payload->>'reason' = ('the tree of ' || (payload->>'tree') || ' lingers');
