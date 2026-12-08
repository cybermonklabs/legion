-- 20261208082032_run_permit.up.sql — keeps a run's permission apart from its admission slot.
-- A slot holder, a run released for a wait and a run already in a working phase receive
-- admission permission at cutover. An admitted issue with neither a slot nor a wait mark,
-- and a hold from admitted with neither, have not started and receive none. A slot supplies
-- its grant time; a released run supplies its release time, the earliest grant evidence
-- still recorded; otherwise the cutover is the time the new permission is granted.
--
-- Before pinning the earlier release, stop the project's daemon and replace <PROJECT>
-- with its project key. Clear only its new permissions: keep every issue, slot, wait mark,
-- phase, claim and queued row the earlier release reads, including retry and lease state.
-- Keep these additive columns and the migration version for other projects. A roll forward
-- does not run this cutover again, so it cannot revive a force grant or another permission
-- that the earlier writer made stale. A later slot grant creates fresh admission permission.
--
-- begin;
-- update issues set run_permit_generation = null, run_permit_granted_at = null,
--   run_permit_source = null, run_permit_owner = null, run_permit_session = null
-- where project = '<PROJECT>' and run_permit_generation is not null;
-- commit;
alter table issues
  add column run_permit_generation bigint check (run_permit_generation >= 0),
  add column run_permit_granted_at timestamptz,
  add column run_permit_source text,
  add column run_permit_owner text,
  add column run_permit_session text,
  add constraint issues_run_permit_shape check (
    num_nonnulls(run_permit_generation, run_permit_granted_at, run_permit_source,
      run_permit_owner, run_permit_session) = 0
    or (num_nonnulls(run_permit_generation, run_permit_granted_at, run_permit_source) = 3
      and ((run_permit_source = 'admission' and run_permit_owner is null and run_permit_session is null)
        or (run_permit_source = 'force' and nullif(run_permit_owner, '') is not null
          and nullif(run_permit_session, '') is not null))));

update issues i set run_permit_generation = i.generation,
  run_permit_granted_at = coalesce((select admitted_at from slots where issue = i.key), i.released_for_wait_at, now()),
  run_permit_source = 'admission'
where i.phase <> 'done' and i.status not in ('done', 'triage', 'backlog', 'icebox')
  and (exists (select 1 from slots where issue = i.key) or i.released_for_wait_at is not null
    or (i.phase not in ('admitted', 'held')
      or (i.phase = 'held' and i.held_from is not null and i.held_from not in ('admitted', 'done'))));
