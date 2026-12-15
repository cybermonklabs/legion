-- The composed workflow's obligation table is project-wide: every issue's
-- apply locks its project's row before reading or changing the table. Points
-- are persisted separately so a sweep can find overdue work after a restart.
--
-- An open obligation's episode is the id of the effect that opened it, minted by the runner's
-- core_subjects (migration 20261214120540). So this way back must run before that migration's,
-- which drops core_subjects and restarts minted at 0: a re-upgrade that kept these tables while
-- minted restarted would mint a new effect at an id an open obligation still names. Migrations
-- roll back highest version first, so 20261214221811 goes before 20261214120540 already; never
-- drop core_subjects or reset minted while any row of these tables remains.
--
-- The release before knows no core_outage outbox kind: none of its lanes lists it and its decoder
-- refuses it. So the way back deletes each queued core_outage row, and an outage issue it would
-- have opened or closed on Dispatch stays as it stands. It knows no core-obligation-owner notice
-- and no core-obligation-controller controller notice either, which tell the owner and the
-- controller of an obligation left open, and it refuses both, so the way back deletes each queued
-- one.
--
-- Way back, with every daemon sharing this database stopped:
--
-- begin;
-- delete from outbox where kind = 'core_outage';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'core-obligation-owner';
-- delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'core-obligation-controller';
-- drop table if exists core_live_obligations;
-- drop table if exists core_outage_origins;
-- drop table if exists core_notice_payloads;
-- drop table if exists core_outage_effects;
-- drop table if exists core_outage_items;
-- drop table if exists core_notice_receipts;
-- drop table if exists core_obligation_points;
-- drop table if exists core_obligation_tables;
-- delete from schema_version where version = 20261214221811;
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

create table core_obligation_points (
  core text not null,
  project text not null,
  generation bigint not null check (generation >= 0),
  issue text not null,
  id bigint not null check (id > 0),
  due bigint not null check (due >= 0),
  kind text not null,
  subject text not null,
  episode bigint not null,
  point text not null,
  primary key (core, project, id),
  foreign key (core, project) references core_obligation_tables (core, project)
);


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

-- A stop's original words are materialized before delivery publishes them;
-- binding identity and delivery state remain in the project state.
create table core_notice_payloads (
  core text not null,
  project text not null,
  notice text not null,
  issue text not null,
  payload jsonb not null,
  primary key (core, project, notice),
  foreign key (core, project) references core_obligation_tables (core, project)
);
create index core_obligation_points_due on core_obligation_points (core, due);

create table core_notice_receipts (
  project text not null check (project <> ''),
  notice_key text not null check (notice_key <> ''),
  recipient_claim text not null check (recipient_claim <> ''),
  session text not null check (session <> ''),
  issue text not null check (issue <> ''),
  kind text not null check (kind <> ''),
  subject text not null check (subject <> ''),
  episode bigint not null check (episode > 0),
  shown_at timestamptz,
  primary key (project, notice_key, session)
);

create table core_outage_items (
  project text not null,
  item bigint not null check (item > 0),
  assignee text not null,
  dispatch_issue text not null default '',
  ended boolean not null default false,
  primary key (project, item)
);

create table core_outage_effects (
  project text not null,
  item bigint not null,
  effect bigint not null check (effect > 0),
  operation text not null check (operation in ('join', 'end')),
  kind text not null default '',
  subject text not null default '',
  episode bigint not null default 0,
  primary key (project, item, effect),
  foreign key (project, item) references core_outage_items (project, item)
);

