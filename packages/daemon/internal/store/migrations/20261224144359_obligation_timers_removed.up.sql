-- The composed workflow table no longer times an obligation (INFRA-6532 spec R7: no work, alert
-- or outage point, no deadline). Its saved state loses each entry's WorkPoint, AlertPoint,
-- OutagePoint, Deadline, WorkDue, OwnerTold, Alerted and Outage keys and the table's Outage and
-- LastOutage keys, which the release's strict decoder refuses. A project whose table holds an
-- open outage item gets that item's end queued on the issue that opened it, under the table's
-- next effect id, as the table's own end would have been; nothing ends it after this release.
-- No queued outage join is kept: nothing joins an outage after this release. Dispatch refuses
-- the end of an item no join opened, and the outbox retries that refusal without limit, so an
-- item keeps its queued ends only when one of its joins has left the outbox: no join of the item
-- is queued, or an obligation the table holds in the item has no queued join. A join that reached
-- Dispatch while its row stayed queued counts as not delivered, and its item's issue stays open.
-- The queued work, alert and outage points, the owner notices of work points, the alerts of
-- alert points and the issue messages of those alerts, whose words promise an outage item, are
-- deleted: this release knows none of them. core_outage_origins, read only to end an outage, is
-- dropped.
--
-- Run the way back for the release that removes the obligation timers with every daemon sharing
-- the database stopped. It recreates core_outage_origins empty, takes each entry's Until key off
-- the saved tables, which the release before does not decode, and deletes each queued point of a
-- declared wait, which it refuses. The deleted points, owner notices, alerts, messages and outage
-- joins and ends do not return, and the entries keep no work, alert or outage point, so the
-- release before times none of the obligations this release saved. The tables keep no
-- LastOutage, so the release before numbers its next outage item from 1 again.
--
-- begin;
-- create table if not exists core_outage_origins (
--   core text not null,
--   project text not null,
--   item bigint not null check (item > 0),
--   issue text not null,
--   primary key (core, project, item),
--   foreign key (core, project) references core_obligation_tables (core, project));
-- update core_obligation_tables t set state = jsonb_set(t.state, '{Table,Entries}', (
--   select coalesce(jsonb_agg(e - 'Until' order by n), '[]'::jsonb)
--   from jsonb_array_elements(t.state->'Table'->'Entries') with ordinality as x(e, n)))
--   where t.core = 'workflow' and jsonb_typeof(t.state->'Table'->'Entries') = 'array';
-- delete from outbox where kind = 'core_point' and payload->>'point' = 'until';
-- delete from schema_version where version = 20261224144359;
-- commit;

insert into outbox (kind, issue, payload, attempts, next_at, last_error)
  select 'core_outage', o.issue, jsonb_build_object('project', t.project, 'action', 'end',
      'item', (t.state->'Table'->>'Outage')::bigint,
      'effect', coalesce((t.state->'Table'->>'LastEffect')::bigint, 0) + 1),
    0, now(), ''
  from core_obligation_tables t
  join core_outage_origins o on o.core = t.core and o.project = t.project
    and o.item = (t.state->'Table'->>'Outage')::bigint
  where t.core = 'workflow' and coalesce((t.state->'Table'->>'Outage')::bigint, 0) > 0;

delete from outbox d
  where d.kind = 'core_outage' and d.payload->>'action' = 'end'
    and exists (select 1 from outbox j
      where j.kind = 'core_outage' and j.payload->>'action' = 'join'
        and j.payload->'project' = d.payload->'project' and j.payload->'item' = d.payload->'item')
    and not exists (select 1 from core_obligation_tables t
      cross join jsonb_array_elements(case when jsonb_typeof(t.state->'Table'->'Entries') = 'array'
        then t.state->'Table'->'Entries' else '[]'::jsonb end) e
      where t.core = 'workflow' and t.project = d.payload->>'project' and e->'Outage' = d.payload->'item'
        and not exists (select 1 from outbox j
          where j.kind = 'core_outage' and j.payload->>'action' = 'join'
            and j.payload->'project' = d.payload->'project' and j.payload->'item' = d.payload->'item'
            and j.payload->'obligation' @> jsonb_build_object('kind', e->'ID'->'Kind',
              'subject', e->'ID'->'Subject', 'episode', e->'ID'->'Episode')));

delete from outbox where kind = 'core_outage' and payload->>'action' = 'join';

update core_obligation_tables t set state = jsonb_set(t.state, '{Table}',
    ((t.state->'Table') - 'Outage' - 'LastOutage')
    || case when coalesce((t.state->'Table'->>'Outage')::bigint, 0) > 0
      then jsonb_build_object('LastEffect', coalesce((t.state->'Table'->>'LastEffect')::bigint, 0) + 1)
      else '{}'::jsonb end
    || case when jsonb_typeof(t.state->'Table'->'Entries') = 'array' then jsonb_build_object('Entries', (
        select coalesce(jsonb_agg(e - 'WorkPoint' - 'AlertPoint' - 'OutagePoint' - 'Deadline' - 'WorkDue'
          - 'OwnerTold' - 'Alerted' - 'Outage' order by n), '[]'::jsonb)
        from jsonb_array_elements(t.state->'Table'->'Entries') with ordinality as x(e, n)))
      else '{}'::jsonb end)
  where t.core = 'workflow' and jsonb_typeof(t.state->'Table') = 'object';

delete from outbox where kind = 'core_point' and payload->>'point' in ('work', 'alert', 'outage');

delete from outbox where (kind = 'notice' and payload->>'kind' = 'core-obligation-owner')
  or (kind = 'controller_notice' and payload->>'kind' = 'core-obligation-alert')
  or (kind = 'dispatch_message' and payload->>'body' like 'Obligation % remains open at its alert point; no agent carries it%');

drop table core_outage_origins;
