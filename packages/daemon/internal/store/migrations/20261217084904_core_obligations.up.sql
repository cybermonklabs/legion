-- The composed workflow's obligation table is project-wide: every issue's
-- apply locks its project's row before reading or changing the table. The
-- points of its obligations are no table's: each is a core_point row of the
-- outbox, due at the point's time (record.CorePoint).
--
-- An open obligation's episode is the id of the effect that opened it, minted by the runner's
-- core_subjects (migration 20261217084903). So this way back must run before that migration's,
-- which drops core_subjects and restarts minted at 0: a re-upgrade that kept these tables while
-- minted restarted would mint a new effect at an id an open obligation still names. Migrations
-- roll back highest version first, so 20261217084904 goes before 20261217084903 already; never
-- drop core_subjects or reset minted while any row of these tables remains.
--
-- The release before knows no core_outage outbox kind and no core_point outbox kind: none of its
-- lanes lists either and its decoder refuses both. So the way back deletes each queued core_outage
-- row, and an outage issue it would have opened or closed on Dispatch stays as it stands, and each
-- queued core_point row, the point of an obligation the dropped tables held. It knows no
-- core-obligation-owner notice, no core-obligation-controller controller notice and no
-- core-obligation-alert controller notice either, which tell the owner of an obligation left open,
-- tell the controller of a step whose start was refused, and alert the people who run the
-- deployment of an obligation still open at its alert point, and it refuses all three, so the way
-- back deletes each queued one. The alert's message on the issue is a dispatch_message row, which
-- the release before knows and posts, so it stays.
--
-- Way back, with every daemon sharing this database stopped:
--
-- begin;
-- delete from outbox where kind = 'core_outage';
-- delete from outbox where kind = 'core_point';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'core-obligation-owner';
-- delete from outbox where kind = 'controller_notice' and payload->>'kind' in ('core-obligation-controller', 'core-obligation-alert');
-- drop table if exists core_live_obligations;
-- drop table if exists core_outage_origins;
-- drop table if exists core_obligation_tables;
-- delete from schema_version where version = 20261217084904;
-- commit;
create table core_obligation_tables (
  core text not null,
  project text not null,
  now bigint not null default 0 check (now >= 0),
  state jsonb not null,
  primary key (core, project)
);

-- A start failure is accepted only while this exact episode is still open.
-- Writers lock the project table first, then the claim, then this row.
create table core_live_obligations (
  core text not null,
  project text not null,
  issue text not null,
  generation bigint not null check (generation >= 0),
  kind text not null,
  subject text not null,
  episode bigint not null check (episode > 0),
  primary key (core, project, kind, subject, episode),
  foreign key (core, project) references core_obligation_tables (core, project)
);

create index core_live_obligations_start on core_live_obligations (project, issue, generation, episode);

-- The lane for OutageEnd must stay a real issue even when the final close is
-- caused by a project-scoped delivery receipt.
create table core_outage_origins (
  core text not null,
  project text not null,
  item bigint not null check (item > 0),
  issue text not null,
  primary key (core, project, item),
  foreign key (core, project) references core_obligation_tables (core, project)
);

