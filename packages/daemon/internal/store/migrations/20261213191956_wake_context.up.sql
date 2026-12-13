-- Idle-release explanations are journaled separately from tasks and loss notices. The outbox ID
-- is retained after acknowledgement because the host can save before the leased start finishes.
-- Neither an outbox foreign key nor cascade is appropriate: finishing a start deletes its row,
-- while an unsupported host must still be able to save the explanation after deployment.
--
-- Roll back with every daemon sharing the database stopped. The earlier release strictly decodes
-- queued supervise payloads, so remove wakeContext before starting it. Keep wake_contexts intact:
-- content and recovery retain every unsaved explanation, including ones whose start already
-- finished and was deleted. The earlier release ignores this table and delivers no rows from it.
-- To recover an explanation during rollback, read its content and recovery from wake_contexts
-- where saved_at is null, ordered by id. Do not delete this table. Re-upgrading applies this file
-- over it and resumes delivery of the same IDs, including acknowledged tombstones.
--
-- begin;
-- update outbox set payload = payload - 'wakeContext' where kind = 'supervise' and payload ? 'wakeContext';
-- delete from schema_version where version = 20261213191956;
-- commit;
create table if not exists wake_contexts (
  id bigint primary key check (id > 0),
  claim_token text not null check (claim_token <> ''),
  issue text not null,
  role text not null,
  wake_kind text not null,
  event_id text not null default '',
  content text not null check (content <> ''),
  recovery jsonb not null,
  created_at timestamptz not null default now(),
  saved_at timestamptz
);
create index if not exists wake_contexts_unsaved_claim on wake_contexts (claim_token, id) where saved_at is null;
