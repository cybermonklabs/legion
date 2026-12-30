-- replaces: 20261119050006_rewrites_and_definitions.up.sql sha256:3edb9c97e45d97292dde0c1cfc9c29274a1777a46f96f3a02b48435380f05838
-- replaces: 20261119050006_rewrites_and_definitions.up.sql sha256:d5ac7c96950d68e7594ecb002b8cbb074b20fb013a656e0542bb34a41643109a
-- replaces: 20261119050006_rewrites_and_definitions.up.sql sha256:eac7df5ec9a1df3a54330ab2542c13d737e1431801cfc621428478fb4e7625ee
create table ask_rewrites (
  ask_id uuid primary key references asks (id) on delete cascade,
  run uuid not null,
  state text not null check (state in ('rewriting', 'rewritten', 'failed')),
  asked_by jsonb not null,
  original jsonb not null,
  question_message uuid,
  reason text,
  calls jsonb not null default '[]',
  started_at timestamptz not null default now(),
  finished_at timestamptz,
  constraint ask_rewrites_finished check ((state = 'rewriting') = (finished_at is null))
);

create table definitions (
  id uuid primary key,
  person text not null,
  ask_id uuid references asks (id) on delete cascade,
  artifact_id uuid references artifacts (id) on delete cascade,
  version int,
  project text,
  words text[] not null,
  inputs text[] not null default '{}',
  definitions jsonb not null default '[]',
  failure text,
  calls jsonb not null default '[]',
  writer text,
  agent_question text,
  agent_answer text,
  agent_answered_at timestamptz,
  created_at timestamptz not null default now(),
  constraint definitions_one_subject check ((ask_id is null) <> (artifact_id is null))
);

-- GET /api/v1/me/definitions reads one person's definitions, the newest first.
create index definitions_person on definitions (person, created_at desc);
-- An ask's delete and a document's removal cascade to the definitions that name them, inside the
-- delete's own transaction, so each column a delete cascades by has an index of the rows that
-- name one, as asks_artifact_id and comments_ask_id are; the table is new, so they cost nothing
-- to build.
create index definitions_ask_id on definitions (ask_id) where ask_id is not null;
create index definitions_artifact_id on definitions (artifact_id) where artifact_id is not null;
