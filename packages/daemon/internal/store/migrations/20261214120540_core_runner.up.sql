-- The runner of the pure cores (internal/corerun) keeps three things beside each core's own tables.
-- core_subjects is one row per subject a core has applied an event to: the runner time of its last
-- apply, which the next apply's time never goes below, and the last effect id its state minted,
-- above which the next apply's effects must take theirs. An apply locks the row, so the applies of
-- one subject run one at a time. core_events is each spent key of a subject, with the runner time
-- it applied at, the source time its event carried (source_at: the time the event's source saw it,
-- which the runner keeps beside the runner time it gives the step), and the effects it emitted,
-- which a repeat of the key is answered. core_effects is each effect the runner keeps until an
-- event naming its id is applied: a result's, or a deadline's delivery at its due time (due, 0 for
-- an effect that is no deadline).
--
-- processed_events keeps no result, so it cannot answer a repeat, and the outbox runs work under a
-- lease: a kept effect is no work, and a deadline's delivery is one apply, so neither fits a row a
-- lane claims and retries.
--
-- No earlier release reads these tables or the owedEffect key a start the core owes carries, which
-- it refuses to decode. The way back drops the tables and takes the key off every queued start,
-- with every daemon sharing the database stopped: what the tables held is the runner's alone, and
-- release before has no runner.
-- No earlier release knows the obligation and obligationGeneration keys of a queued start either,
-- which name the episode the start the core owes belongs to, and it refuses them too, so the way
-- back takes them off every queued start as well.
--
-- core_subjects holds the minted id each open obligation's episode names (migration
-- 20261214221811, core_obligation_tables and core_obligation_points). Dropping core_subjects
-- restarts minted at 0, so this way back must run only once that migration's way back has dropped
-- those tables: never drop core_subjects while an open obligation remains, or a new effect would
-- mint an id the obligation still names.
--
-- begin;
-- drop table if exists core_effects;
-- drop table if exists core_events;
-- drop table if exists core_subjects;
-- update outbox set payload = payload - 'owedEffect' where kind = 'supervise' and payload ? 'owedEffect';
-- update outbox set payload = payload - 'obligation' - 'obligationGeneration' where kind = 'supervise' and (payload ? 'obligation' or payload ? 'obligationGeneration');
-- delete from schema_version where version = 20261214120540;
-- commit;
create table core_subjects (
  core text not null,
  subject text not null,
  now bigint not null check (now >= 0),
  minted bigint not null check (minted >= 0),
  primary key (core, subject)
);

create table core_events (
  core text not null,
  subject text not null,
  key text not null check (key <> ''),
  at bigint not null,
  source_at bigint not null check (source_at >= 0),
  effects jsonb not null,
  primary key (core, subject, key)
);

create table core_effects (
  core text not null,
  subject text not null,
  id bigint not null check (id > 0),
  kind text not null,
  due bigint not null default 0 check (due >= 0),
  effect jsonb not null,
  primary key (core, subject, id)
);

-- A sweep reads the deadlines of one core in due order; every other kept effect is read by subject.
create index core_effects_due on core_effects (core, due) where due <> 0;
