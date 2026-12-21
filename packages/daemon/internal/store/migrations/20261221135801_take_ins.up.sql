-- Stop the daemons and settle all take-ins before rollback. The previous daemon cannot
-- recover an interrupted Dispatch move or hold an adopted issue for its first plan.
--
-- begin;
-- do $$ begin
--   if to_regclass('take_ins') is not null then
--     if exists (
--       select 1 from take_ins t where state = 'pending' or (state = 'taken' and exists (
--         select 1 from issues i where i.tree = t.tree and i.key = any(t.issues)
--           and (t.moved->>i.key)::bigint <= i.generation and i.phase = 'admitted'
--           and not exists (select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation and p.source = 'owner')
--       ))
--     ) then raise exception 'settle pending take-ins and register the adopted issues'' first plans before rollback'; end if;
--   end if;
-- end $$;
-- delete from outbox where kind = 'take_in' or (kind = 'notice' and payload->>'kind' = 'take-in-refused');
-- drop table if exists take_ins;
-- delete from schema_version where version = 20261221135801;
-- commit;
create table take_ins (
    operation uuid primary key,
    issue text not null,
    tree text not null,
    parent text not null,
    expected_parent text,
    session text not null,
    task text not null,
    block_id text not null,
    include_children boolean not null,
    issues text[] not null check (issue = any(issues)),
    state text not null check (state in ('pending', 'taken', 'refused')),
    generation bigint,
    moved jsonb not null default '{}',
    refusal_code text not null default '',
    refusal_message text not null default '',
    check ((state = 'taken') = (generation is not null)),
    check ((state = 'refused') = (refusal_code <> ''))
);
create unique index take_ins_pending_issue on take_ins (issue) where state = 'pending';
create index take_ins_issues on take_ins using gin (issues) where state in ('pending', 'taken');
