-- Earlier releases record a parent's run as started when its first child starts, even if the
-- parent is still admitted. A plan or an architect claim alone witnesses no start.
--
-- An earlier release also started an admitted root by itself once every design gate step it
-- registered had opened, after its blockers and children cleared; its architect was never asked
-- for a design report. Such a root takes the legacy receipt too, which names no architect, so its
-- children and its own start still wait for the gate. A root with a step that never opened is
-- still in design and reports under the new prompt.
--
-- To roll back, stop every daemon using the database. The earlier release reads
-- neither the receipt nor its schema column. A later roll forward takes a fresh
-- witness of any work the earlier release started.
--
-- begin;
-- alter table issues drop column if exists work_start;
-- delete from schema_version where version = 20261221081849;
-- commit;

alter table issues add column if not exists work_start jsonb check (jsonb_typeof(work_start) = 'object');

with starts as (
  select issue, min(started_at) as at
  from (
    select issue, started_at from step_starts where kind = 'step' and starts > 0 and started_at is not null
    union all
    select issue, started_at from run_retros
  ) started
  group by issue
)
update issues i set work_start = jsonb_build_object('at', coalesce(s.at, i.moved_at), 'generation', i.generation)
from issues known left join starts s on s.issue = known.key
where i.key = known.key and i.work_start is null
  and (s.at is not null or coalesce(i.held_from, i.phase) in (
    'awaiting_children', 'planning', 'implementing', 'testing', 'reviewing',
    'step', 'accepting', 'retro', 'merging', 'verifying'
  ) or (
    i.key = i.tree and i.phase in ('admitted', 'awaiting_person')
    and exists (select 1 from design_gates g where g.issue = i.key)
    and not exists (select 1 from design_gates g where g.issue = i.key and not g.ever_opened)
  ));
