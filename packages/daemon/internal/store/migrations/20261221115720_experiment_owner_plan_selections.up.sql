-- 20261221115720_experiment_owner_plan_selections.up.sql — keep the first recorded owner-plan
-- selection for an issue drawn into the default-plan group, independently of its immutable draw.
-- The first-step decision writes the row even when the worker has not started. A later generation
-- can take the default steps or remove earlier plan rows without erasing the observation.
--
-- For earlier releases, seed only generations whose earliest recorded run of step 1 names a
-- recorded owner version of that same generation and document. A pending owner plan, a run whose
-- version no longer stands, and an owner edit after the default steps started prove no selection.
-- The daemon does not reconstruct history at runtime.
--
-- Way back: with the daemons that share this database stopped, remove this migration's version.
-- The earlier release never reads or writes this table. Keep it and its observations so a later
-- upgrade preserves recorded choices it cannot reconstruct, and seeds any newly provable runs.
--
-- delete from schema_version where version = 20261221115720;

create table if not exists experiment_owner_plan_selections (
    issue_key text primary key references issues(key) on delete cascade,
    generation bigint not null check (generation > 0)
);

insert into experiment_owner_plan_selections (issue_key, generation)
select first_step.issue, min(first_step.generation)
from (
    select distinct on (run.issue, run.generation)
        run.issue, run.generation, run.plan_version, run.plan_artifact
    from experiment_assignments draw
    join step_starts run on run.issue = draw.issue_key
    where draw.plan = 'default' and run.kind = 'step' and run.place = 1
        and run.generation > 0 and run.starts > 0 and run.started_at is not null
    order by run.issue, run.generation, run.started_at, run.entry, run.task, run.starts
) first_step
join issue_plans plan on plan.issue = first_step.issue and plan.generation = first_step.generation
    and plan.version = first_step.plan_version and plan.artifact_id = first_step.plan_artifact
where plan.source = 'owner'
group by first_step.issue
on conflict (issue_key) do nothing;
