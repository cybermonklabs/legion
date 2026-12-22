-- The project policy comes from daemon configuration. Keep the list of projects
-- whose old approval rows still need to be read at their first boot.
--
-- Stop all daemons on this database before running the way back. The earlier
-- release needs gate rows to publish the tree's standing and to reread approvals
-- from Dispatch. For a missing step with no usable approval, see
-- docs/rollbacks/20261221083923_design_opening.md.
--
-- begin;
-- insert into design_gates (issue, step, artifact_id, latest_version, approved_version,
--                           approved_seq, approved_at, ever_opened)
-- select distinct on (a.issue, a.step)
--        a.issue, a.step, a.document, a.version, a.version, nullif(a.approval_seq, 0), a.approval_at,
--        exists (select 1 from design_openings o where o.issue = a.issue)
-- from design_approvals a
-- where not exists (
--   select 1 from design_review_verdicts v
--   where (v.issue, v.document, v.version) = (a.issue, a.document, a.version)
--     and not v.approved
-- )
-- order by a.issue, a.step, a.version desc, a.approval_seq desc, a.approval_at desc nulls last, a.document
-- on conflict (issue, step) do nothing;
-- drop table if exists design_review_verdicts;
-- drop table if exists design_opening_backfills;
-- drop table if exists design_approvals;
-- drop table if exists design_openings;
-- alter table outbox drop column if exists awaits_implementation_approval;
-- delete from schema_version where version = 20261221083923;
-- commit;

create table design_openings (
  issue text primary key references issues(key) on delete cascade
);

create table design_approvals (
  issue text not null references issues(key) on delete cascade,
  document text not null,
  step text not null check (step in ('spec', 'criteria')),
  version integer not null check (version > 0),
  approval_seq bigint not null default 0,
  approval_at timestamptz,
  legacy_news_key boolean not null default false,
  primary key (issue, document, version)
);

create table design_review_verdicts (
  issue text not null references issues(key) on delete cascade,
  document text not null,
  step text not null check (step in ('spec', 'criteria')),
  version integer not null check (version > 0),
  approved boolean not null,
  review_seq bigint not null default 0 check (review_seq >= 0),
  review_at timestamptz,
  primary key (issue, document, version)
);

create table design_opening_backfills (project text primary key);
insert into design_opening_backfills (project)
select distinct project from issues where project <> '';

alter table outbox add column awaits_implementation_approval boolean not null default false;
