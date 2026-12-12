-- 20261212051248_messages.up.sql — the messages engine tasks send to other keys, and their timers.
--
-- A task's message to a key (engine.Send) or its timer (engine.SendAt) is a row of this table,
-- written in the sending task's own transaction, so the row exists exactly when that task
-- committed. The engine's pump reads its project's due rows in due order (messages_due) and
-- delivers each one in a task on the row's key, whose opening statements delete the row: each
-- message is delivered once, also when the daemon stopped between the send's commit and the
-- delivery. The table is apart from the outbox, so a stalled outbox delays no message.
--
-- The engine accepts at most 64 KiB of JSON input; jsonb adds spaces to its text representation,
-- so the table permits up to twice that size. A failed delivery waits its backoff.
--
-- It carries no way back: a release before this one reads and writes no messages table, so a
-- rollback leaves the table standing.
create table messages (
  id bigint generated always as identity primary key,
  project text not null,
  key text not null,
  kind text not null,
  payload jsonb not null,
  due_at timestamptz not null default now(),
  attempts integer not null default 0,
  sent_at timestamptz not null default now(),
  constraint messages_payload_bound check (octet_length(payload::text) <= 131072)
);
create index messages_due on messages (project, due_at, id);
create index messages_retry_key on messages (project, key, id) where attempts > 0;
