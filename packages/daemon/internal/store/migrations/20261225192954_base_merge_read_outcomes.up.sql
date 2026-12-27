-- begin;
-- update outbox as job set payload = jsonb_set(job.payload, '{pulls}', (
--   select jsonb_agg(case when saved.outcome is null then target.pull else
--     target.pull || jsonb_build_object('outcome', saved.outcome) end order by target.position)
--   from jsonb_array_elements(job.payload->'pulls') with ordinality as target(pull, position)
--   left join base_merge_read_outcomes as saved on saved.outbox_id = job.id
--     and saved.repo = target.pull->>'repo' and saved.number = (target.pull->>'number')::int))
-- where exists (select 1 from base_merge_read_outcomes where outbox_id = job.id);
-- drop table base_merge_read_outcomes;
-- delete from schema_version where version = 20261225192954;
-- commit;
create table base_merge_read_outcomes (
  outbox_id bigint not null references outbox(id) on delete cascade,
  repo text not null,
  number integer not null,
  outcome text not null check (outcome in ('answered', 'no_answer', 'superseded')),
  primary key (outbox_id, repo, number)
);
