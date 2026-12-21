-- A step start or run retro counts only in the issue's current generation. An issue's phase
-- (or the phase it was held from) can also show work started. An admitted parent may already
-- have a run retro because its first child started. A plan or an architect claim alone proves
-- no start.
--
-- An open design gate without a start witness does not make a receipt: an admitted root's
-- first worker waits for its architect's design report even if its gate opened before upgrade.
--
-- To roll back, stop every daemon using the database. The earlier release refuses supervise
-- requests with the childDesign key and notices of kind design-report-needed. Remove the notice
-- marks too so a later release can ask for a missing report again. The earlier release does not
-- read the receipt column. A later roll forward checks again for work that has started.
--
-- begin;
-- update outbox set payload = payload - 'childDesign' where kind = 'supervise' and payload ? 'childDesign';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'design-report-needed';
-- delete from processed_events where source = 'design-report-needed';
-- alter table issues drop column if exists work_start;
-- delete from schema_version where version = 20261221081849;
-- commit;

alter table issues add column if not exists work_start jsonb check (jsonb_typeof(work_start) = 'object');

-- The step-run migration can arrive after this one on an existing database.
do $$
declare
  step_generation text := case when exists (
    select 1 from pg_attribute
    where attrelid = 'step_starts'::regclass and attname = 'generation' and not attisdropped
  ) then 's.generation' else '(s.record->>''generation'')::bigint' end;
begin
  execute format($backfill$
    with starts as (
      select started.issue, min(started.started_at) as at
      from (
        select s.issue, %s as generation, s.started_at from step_starts s
        where s.kind = 'step' and s.starts > 0 and s.started_at is not null
        union all
        select issue, generation, started_at from run_retros
      ) started join issues i on i.key = started.issue and i.generation = started.generation
      group by started.issue
    )
    update issues i set work_start = jsonb_build_object('at', coalesce(s.at, i.moved_at), 'generation', i.generation)
    from issues known left join starts s on s.issue = known.key
    where i.key = known.key and i.work_start is null
      and (s.at is not null or coalesce(i.held_from, i.phase) in (
        'awaiting_children', 'planning', 'implementing', 'testing', 'reviewing',
        'step', 'accepting', 'retro', 'merging', 'verifying'
      ))
  $backfill$, step_generation);
end $$;
