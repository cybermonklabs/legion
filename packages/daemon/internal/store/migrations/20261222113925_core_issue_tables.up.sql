-- 20261222113925_core_issue_tables.up.sql — the composed workflow's obligation table, split per
-- issue.
--
-- Migration 20261217084904_core_obligations kept one obligation table per project: the state of
-- core_obligation_tables is the composed state the release before saved, {"Table": {"Entries",
-- "Highest", "Outage", "LastOutage", "LastEffect"}, "Issues": null}, which every apply of the
-- project locked and wrote, so two applies of one project waited on each other. This release keeps
-- one table per issue. An obligation's issue is its subject before the first '/', and its core
-- opens, closes and withdraws it only in an apply to that issue (internal/core/daemon/table.go).
-- core_issue_tables holds each issue's table: its entries and Highest rows, each in the order the
-- project table held them, the counter its effects take their ids from, and the runner time of the
-- table's last apply (now; the project table's now for a table this migration splits out).
-- core_obligation_tables keeps the project's one outage row (internal/core/daemon's OutageRow: the
-- open item, the last item opened, the identities of the open obligations of every issue in the
-- item, in the project table's entry order, and the counter outage_join and outage_end take their
-- ids from), and loses its now. Every counter starts at the project table's LastEffect, so each id
-- minted after this migration stands above each id minted before it. Dispatch keys each outage
-- write by (project, item, effect), and only the outage row's counter numbers those writes, so
-- their ids stay unique in the project.
-- The spent-point backfill runs before the split: it restores missing rows in the project-table
-- shape, so the split can carry their counters into the new outage rows.
--
-- The runner applies a point once under the key point:<project>:<kind>:<episode>:<point>:<subject>,
-- which names the point's obligation and which of its points it is (corerun.Runner.DeliverPoint);
-- the release before applied it under point:<project>:<id>, the id of the effect that asked it. The
-- queued core_point rows keep their shape, and both releases read them, so they stay, both ways:
--   - A point applied again across the change acts once, by the table's own rules: a point event
--     acts on an entry only while that point's mark (WorkDue, Alerted, Outage) is not set, and the
--     point of an ended obligation finds no entry.
--   - An old key never equals a new one: the new key holds the obligation's kind before its
--     episode, and the old key holds nothing after the id. So no key one release spent answers a
--     point of the other release as a repeat.
--   - New ids start above every old id, and the way back starts the project table above every id
--     this release minted. So the release before, rolled back to, asks no point under an id it
--     spent before this migration or that this release queued.
--
-- Upgrade by database: stop all daemons on it, start one on the new release to
-- migrate it, then start the others on that release. Earlier daemons still lock and read
-- core_obligation_tables.now; once it is dropped, their composed applies fail. Intake can give
-- up on events that keep failing past its retry window.
--
-- Way back, with every daemon sharing this database stopped. Run the way back of
-- 20261222114141_core_issue_tables_fence first. Run this way back before the one for
-- 20261218200127_legacy_agent_waits, which reads the project table in the shape this gives back.
-- This joins each project's issue tables into the project table the release before
-- reads: the entries and the Highest rows of each issue table, issue after issue in the order of
-- their keys, each issue's in the order its table holds them; the open item and the last item of
-- the outage row; the greatest of the outage row's counter and every issue table's as LastEffect,
-- so the release before mints above every id this release minted; and the latest now of the
-- project's issue tables as the project table's now, 0 where the project has none (such a project's
-- table holds no obligation, so no point of it waits on that time).
--
-- begin;
-- do $$ begin
--   if exists (select 1 from schema_version where version = 20261222114141) then
--     raise exception 'run the way back of 20261222114141 first';
--   end if;
-- end $$;
-- alter table core_obligation_tables add column now bigint not null default 0 check (now >= 0);
-- update core_obligation_tables t set
--   now = coalesce((select max(i.now) from core_issue_tables i where i.core = t.core and i.project = t.project), 0),
--   state = jsonb_build_object('Table', jsonb_build_object(
--     'Entries', (select jsonb_agg(x.e order by i.issue, x.n) from core_issue_tables i,
--       jsonb_array_elements(coalesce(nullif(i.state->'Entries', 'null'), '[]')) with ordinality x (e, n)
--       where i.core = t.core and i.project = t.project),
--     'Highest', (select jsonb_agg(x.h order by i.issue, x.n) from core_issue_tables i,
--       jsonb_array_elements(coalesce(nullif(i.state->'Highest', 'null'), '[]')) with ordinality x (h, n)
--       where i.core = t.core and i.project = t.project),
--     'Outage', (t.state->>'Item')::bigint,
--     'LastOutage', (t.state->>'LastItem')::bigint,
--     'LastEffect', greatest((t.state->>'LastEffect')::bigint, coalesce((select max((i.state->>'LastEffect')::bigint)
--       from core_issue_tables i where i.core = t.core and i.project = t.project), 0))),
--     'Issues', null);
-- drop table core_issue_tables;
-- delete from schema_version where version = 20261222113925;
-- commit;
create table core_issue_tables (
  core text not null,
  project text not null,
  issue text not null,
  now bigint not null default 0 check (now >= 0),
  state jsonb not null,
  primary key (core, project, issue),
  foreign key (core, project) references core_obligation_tables (core, project)
);

-- Expand the entries once: both the issue tables and the project's ordered outage members use them.
with entries as materialized (
  select t.core, t.project, x.body, x.ordinal
  from core_obligation_tables t
  cross join lateral jsonb_array_elements(coalesce(nullif(t.state->'Table'->'Entries', 'null'), '[]'))
    with ordinality x (body, ordinal)
), issue_rows as (
  select core, project, issue,
    jsonb_agg(body order by ordinal) filter (where is_entry) as entries,
    jsonb_agg(body order by ordinal) filter (where not is_entry) as highest
  from (
    select e.core, e.project, split_part(e.body->'ID'->>'Subject', '/', 1) as issue,
      e.body, e.ordinal, true as is_entry
    from entries e
    union all
    select t.core, t.project, split_part(x.body->>'Subject', '/', 1),
      x.body, x.ordinal, false
    from core_obligation_tables t
    cross join lateral jsonb_array_elements(coalesce(nullif(t.state->'Table'->'Highest', 'null'), '[]'))
      with ordinality x (body, ordinal)
  ) rows
  group by core, project, issue
), split as (
  insert into core_issue_tables (core, project, issue, now, state)
  select t.core, t.project, i.issue, t.now, jsonb_build_object(
    'Entries', i.entries, 'Highest', i.highest,
    'LastEffect', coalesce((t.state->'Table'->>'LastEffect')::bigint, 0))
  from core_obligation_tables t join issue_rows i using (core, project)
), outage_members as (
  select core, project, jsonb_agg(body->'ID' order by ordinal) as members
  from entries
  where coalesce((body->>'Outage')::bigint, 0) <> 0
  group by core, project
)
update core_obligation_tables t set state = jsonb_build_object(
  'Item', coalesce((old.state->'Table'->>'Outage')::bigint, 0),
  'LastItem', coalesce((old.state->'Table'->>'LastOutage')::bigint, 0),
  'Members', m.members,
  'LastEffect', coalesce((old.state->'Table'->>'LastEffect')::bigint, 0))
from core_obligation_tables old left join outage_members m using (core, project)
where t.core = old.core and t.project = old.project;

alter table core_obligation_tables drop column now;
