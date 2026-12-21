-- The project policy comes from daemon configuration. Keep the list of projects
-- whose old approval rows still need to be read at their first boot.
--
-- Run the way back with the daemons stopped. The earlier release republishes its
-- verdict and queues approval rereads from its retained gate rows on restart.
--
-- begin;
-- drop table if exists design_opening_backfills;
-- drop table if exists design_approvals;
-- drop table if exists design_openings;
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

create table design_opening_backfills (project text primary key);
insert into design_opening_backfills (project)
select distinct project from issues where project <> '';

delete from outbox where kind in ('gate_seed', 'pending_basis_seed');
