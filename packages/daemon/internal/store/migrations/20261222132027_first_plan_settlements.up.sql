-- A stop before the first step keeps the selected default plan or copies the earlier version
-- with its original giver and time. A registration alone writes neither. A default written
-- solely to run a retro after close does not prove first-step selection.
-- Without a surviving witness, a generation may settle again at its design report or its promotion.
-- To roll back, stop every daemon using the database; removing the marker leaves the plans in place.
--
-- begin;
-- drop table if exists first_plan_settlements;
-- delete from schema_version where version = 20261222132027;
-- commit;

create table if not exists first_plan_settlements (
  issue text not null,
  generation bigint not null,
  primary key (issue, generation)
);

insert into first_plan_settlements (issue, generation)
select p.issue, p.generation
from issue_plans p
where p.generation > 0 and (
  (p.source = 'default' and not exists (
    select 1 from run_retros r
    where r.issue = p.issue and r.generation = p.generation and r.opened_at is not null
  ))
  or (p.source = 'owner' and exists (
    select 1 from issue_plans earlier
    where earlier.issue = p.issue and earlier.generation < p.generation
      and earlier.source = p.source and earlier.version = p.version
      and earlier.artifact_id = p.artifact_id and earlier.given_by = p.given_by
      and earlier.given_at = p.given_at
  ))
)
union
select issue, generation from plan_tasks where branch <> '' and generation > 0
union
select issue, generation from step_starts where kind = 'step' and starts > 0
union
select issue_key, generation from experiment_owner_plan_selections
union
select key, (work_start->>'generation')::bigint from issues
where nullif(work_start->>'claim', '') is not null and work_start->>'generation' is not null
on conflict (issue, generation) do nothing;

create or replace trigger first_plan_settlements_tree_fence
  after insert or update or delete on first_plan_settlements
  for each row execute function legion_tree_fence('issue', 'issue');

create or replace trigger first_plan_settlements_truncate_fence
  before truncate on first_plan_settlements
  for each statement execute function legion_tree_fence();
