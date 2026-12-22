-- A daemon before this table runs a bound child as an issue of its own, with its own slot and plan,
-- so the way back refuses while a binding is in force: while the declaring issue's current
-- generation holds the declaring task. Finish or cancel each such task first.
--
-- begin;
-- do $$ begin
--   if to_regclass('sub_workflows') is not null and exists (
--     select 1 from sub_workflows b join issues i on i.key = b.issue and i.generation = b.generation
--   ) then raise exception 'finish or cancel each task that binds a sub-workflow before rollback'; end if;
-- end $$;
-- drop table if exists sub_workflows;
-- delete from schema_version where version = 20261222034520;
-- commit;
create table sub_workflows (
    child text primary key,
    issue text not null,
    generation bigint not null,
    task text not null,
    owner text not null check (owner <> ''),
    check (child <> issue),
    foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade
);
create index sub_workflows_declaring on sub_workflows (issue, generation);
