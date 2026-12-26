-- It carries no way back: earlier releases ignore the nullable column and the added snapshot fields.
alter table submitted_reviews add column process_generation bigint check (process_generation > 0);

with retained as (
  select i.issue, jsonb_agg(case when c.token is null then held.value else held.value || jsonb_build_object(
    'review_launch_head', c.review_launch_head, 'review_launch_generation', c.review_launch_generation)
    end order by held.ordinality) as claims
  from task_workflow_imports i
  cross join lateral jsonb_array_elements(i.legacy->'claims') with ordinality as held(value, ordinality)
  left join claims c on c.issue = i.issue and c.token = held.value->>'token'
    and c.session <> '' and c.session = held.value->>'session'
    and c.generation = (held.value->>'generation')::bigint
    and c.review_launch_generation = c.generation and c.generation > 0
    and c.review_launch_head <> ''
  where i.payload is null and i.imported_at is null
  group by i.issue
  having count(c.token) > 0
)
update task_workflow_imports i
set legacy = jsonb_set(i.legacy, '{claims}', retained.claims)
from retained
where i.issue = retained.issue and i.payload is null and i.imported_at is null;
