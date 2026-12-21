-- 20261208082032_run_permit.up.sql — keeps a run's permission apart from its admission slot.
-- A slot holder, a run released for a wait and a run already in a working phase receive
-- admission permission at cutover. An admitted issue with neither a slot nor a wait mark,
-- and a hold from admitted with neither, have not started and receive none. A slot supplies
-- its grant time; a released run supplies its release time, the earliest grant evidence
-- still recorded; otherwise the cutover is the time the new permission is granted.
-- A phase carried into an unopened hand-over tree proves no admission of that new generation.
-- Neither does a member's old phase while its re-admitted tree still owes its members and has
-- not been promoted. A root with a slot, a wait-release mark or standing past admitted was
-- already promoted by an earlier release. Without that evidence, these carried phases alone
-- receive no permission. No issue of a tree whose root is out of the workflow (triage, backlog,
-- icebox or done) with no linger left to run, such as a parked tree, receives permission by any
-- of these signs: such a tree runs nothing, and its return needs admission. A tree still in its
-- linger keeps its runs in flight.
--
-- run_permit_cutovers holds one row for each project whose admission has taken its runs in
-- flight into the rule (record.Store.CutOverRunPermits). A project's first admission pass on
-- this release writes its row and grants admission permission to its slot holders, to its runs
-- released for a wait and to its runs in phases past their first start, in the same transaction
-- and before the pass reads them. So a project whose earlier daemon kept starting runs after this
-- migration ran for another project of the same database takes those runs in at its own first
-- pass, and a run's phase alone grants nothing after that pass.
--
-- Before pinning the earlier release, stop the project's daemon and replace <PROJECT>
-- with its project key. Clear its new permissions and its cutover row. This release keeps a
-- run's row in accepting, retro and merging by the phase alone, so it marks every queued start
-- of those phases as waiting for a slot; the earlier release keeps a row there only for a live
-- binding of the effective review approval (20261201135504_slot_binding), and releases the row
-- of every other such run, so a marked start of one would never run under it. Remove that mark
-- from each such start of the project whose issue holds no live binding, leased or not, as
-- 20261201135504_slot_binding's own way back does: the stopped daemon holds no lease it will
-- finish. Keep every issue, slot, wait mark, phase, claim and queued row the earlier release
-- reads, including each row's identity, retry and lease state and every other payload field.
-- Keep these additive columns, the table and the migration version for other projects. A roll
-- forward does not run this migration again, so it cannot revive a force grant or another
-- permission that the earlier writer made stale; the project's first admission pass on this
-- release finds no cutover row and takes the runs the earlier writer left in flight into the rule
-- again, with fresh admission permission at their current generations.
--
-- begin;
-- update issues set run_permit_generation = null, run_permit_granted_at = null,
--   run_permit_source = null, run_permit_owner = null, run_permit_session = null
-- where project = '<PROJECT>' and run_permit_generation is not null;
-- delete from run_permit_cutovers where project = '<PROJECT>';
-- update outbox set payload = payload - 'needsSlot'
-- where kind = 'supervise' and payload->>'op' = 'start' and payload->>'needsSlot' = 'true'
--   and payload->>'phase' in ('accepting', 'retro', 'merging') and split_part(issue, '-', 1) = '<PROJECT>'
--   and not exists (select 1 from issues i where i.key = outbox.issue
--     and i.slot_binding_tree = i.tree and i.slot_binding_generation = i.generation);
-- commit;
create table run_permit_cutovers (
  project text primary key check (project <> ''),
  cut_over_at timestamptz not null
);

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
        or (run_permit_source = 'force' and nullif(run_permit_owner, '') is not null))));

update issues i set run_permit_generation = i.generation,
  run_permit_granted_at = coalesce((select admitted_at from slots where issue = i.key), i.released_for_wait_at, now()),
  run_permit_source = 'admission'
where i.phase <> 'done' and i.status not in ('done', 'triage', 'backlog', 'icebox')
  and not exists (select 1 from issues root where root.key = i.tree
    and root.status in ('done', 'triage', 'backlog', 'icebox')
    and (root.linger_until is null or root.linger_until <= now()))
  and (exists (select 1 from slots where issue = i.key) or i.released_for_wait_at is not null
    or (i.handed_over_from = '' and (i.phase not in ('admitted', 'held')
      or (i.phase = 'held' and i.held_from is not null and i.held_from not in ('admitted', 'done')))
      and not exists (select 1 from issues root where root.key = i.tree and root.members_owed
        and root.released_for_wait_at is null
        and not exists (select 1 from slots where slots.issue = root.key)
        and (root.handed_over_from <> '' or root.phase = 'admitted'
          or (root.phase = 'held' and root.held_from = 'admitted')))));
