-- 20261221115720_experiment_owner_plan_selections.up.sql — keep the first recorded owner-plan
-- selection for an issue drawn into the default-plan group, independently of its immutable draw.
-- The first-step decision writes the row even when the worker has not started. A later generation
-- can take the default steps or remove earlier plan rows without erasing the observation.
--
-- Legacy rows can come from rolling back past the default-plan experiment: the old daemon runs
-- an owner plan without reading the default draw that the database still holds. Seed only
-- generations whose earliest recorded first-step run names an owner plan that was the highest
-- version given by that start. Older migrations stamped run versions later and may leave only
-- a restart. An untimed or uncounted first run, a missing predecessor, or a later version proves
-- no selection. The daemon does not reconstruct history at runtime.
--
-- The release before never reads the table. The way back, the paragraph below, run with every
-- daemon that shares the database stopped, drops the table and deletes this version's row. What it
-- costs: the roll forward applies this file again and seeds only the selections the step runs and
-- plan rows still prove, by the checks above. A selection whose first-step run or owner plan rows
-- are gone by then is lost, and the readout counts that issue under its default draw again.
--
-- begin;
-- drop table if exists experiment_owner_plan_selections;
-- delete from schema_version where version = 20261221115720;
-- commit;

create table experiment_owner_plan_selections (
    issue_key text primary key references issues(key) on delete cascade,
    generation bigint not null check (generation > 0)
);

with first_recorded_per_task as (
    select distinct on (run.issue, run.generation, run.task)
        run.issue, run.generation, run.task, run.starts, run.started_at, run.entry,
        run.plan_version, run.plan_artifact, run.run
    from experiment_assignments draw
    join step_starts run on run.issue = draw.issue_key
    where draw.plan = 'default' and run.kind = 'step' and run.place = 1
        and run.generation > 0 and run.starts > 0
    order by run.issue, run.generation, run.task, run.starts
), first_step as (
    select distinct on (candidate.issue, candidate.generation) candidate.*,
        bool_and(candidate.run <> 'uncounted' and candidate.started_at is not null and candidate.starts = 1 + coalesce((
            -- A task's count continues across generations. A gap before any task's first
            -- recorded run makes the generation ambiguous, even if that run has a timestamp.
            select max(earlier.starts) from step_starts earlier
            where earlier.issue = candidate.issue and earlier.task = candidate.task
                and earlier.kind = 'step' and earlier.place = 1
                and earlier.generation < candidate.generation
        ), 0)) over (partition by candidate.issue, candidate.generation) as complete
    from first_recorded_per_task candidate
    order by candidate.issue, candidate.generation, candidate.started_at nulls first, candidate.entry, candidate.task
)
insert into experiment_owner_plan_selections (issue_key, generation)
select first_step.issue, min(first_step.generation)
from first_step
join issue_plans plan on plan.issue = first_step.issue and plan.generation = first_step.generation
    and plan.version = first_step.plan_version and plan.artifact_id = first_step.plan_artifact
where first_step.complete and plan.source = 'owner' and plan.given_at <= first_step.started_at
    and not exists (
        select 1 from issue_plans newer
        where newer.issue = plan.issue and newer.generation = plan.generation
            and newer.version > plan.version and newer.given_at <= first_step.started_at
    )
group by first_step.issue;
