-- Keep the column on rollback so a shallow roll-forward keeps the plan's explicit choices.
-- A deeper rollback can drop plan_tasks. Forget this migration so roll-forward can restore the column.
--
-- delete from schema_version where version = 20261224173145;

do $$
begin
    if exists (
        select 1 from pg_attribute
        where attrelid = 'plan_tasks'::regclass and attname = 'does_not_merge' and not attisdropped
    ) then
        return;
    end if;

    alter table plan_tasks add column does_not_merge boolean not null default false;

    with sinks as (
        select t.issue, t.generation, t.task, t.running_kind, t.state
        from plan_tasks t
        where not exists (
            select 1 from plan_tasks consumer
            where consumer.issue = t.issue and consumer.generation = t.generation
                and t.task = any(consumer.needs)
        )
    ), deliveries as (
        select issue, generation, case
            when count(*) = 1 then min(task)
            when count(*) filter (where running_kind = 'merge') = 1
                and count(*) filter (where running_kind is distinct from 'merge' and state not in ('done', 'left')) = 0
                then min(task) filter (where running_kind = 'merge')
            end as task
        from sinks
        group by issue, generation
    )
    update plan_tasks t
    set merges = t.task = delivery.task,
        does_not_merge = t.task <> delivery.task
    from deliveries delivery
    where t.issue = delivery.issue and t.generation = delivery.generation and delivery.task is not null;
end;
$$;
