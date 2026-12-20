-- packages/envoy/internal/cipher/store/migrations/0065_github_write_keys.up.sql
-- github_write_keys: one row for each attempt of a GitHub write an agent's session sent through
-- the airlock proxy (proxy's github_keyed.go). GitHub takes no idempotency key for a comment, a
-- review, an issue, a rerun or a dispatch, and a write whose answer never reached gh cannot be told
-- from one GitHub never took. So the proxy keys each write: key is the SHA-256 of the enrollment,
-- the session, the account, the method, the target and the SHA-256 of the body the caller sent, and
-- attempt is the id of one attempt of it, 16 lowercase hex digits, which a comment's body carries
-- as its hidden marker. Every broker pod reads and writes the same rows, so two identical writes
-- that reach two pods at once are still one attempt.
--
-- A row is admitted before its write is sent: the insert of a sending row, which
-- github_write_keys_open makes the only open row of its key. A second identical write while one
-- is open joins it rather than sending again: it waits for a sending row to settle, and takes a
-- settled one's answer. state is where the attempt stands:
--   - sending: a call holds it (holder, held_at) and is sending it or reading what it made;
--   - done: GitHub answered that it made the write, and gh was given that answer;
--   - refused: GitHub answered that it did not make the write, or the send never left the proxy;
--   - unresolved: GitHub's answer does not say what it did (a 5xx, a lost connection, a timeout),
--     so the next identical write reads what this one made before anything is sent again;
--   - undelivered: GitHub answered, and the proxy's copy of that answer to gh failed, so the next
--     identical write is given the stored answer;
--   - lapsed: the row was still open when its window (keyedWindow, 15 minutes from its last send)
--     passed, so an identical write after it is a new attempt.
-- A done, refused or lapsed row is closed: an identical write after it is a deliberate repeat, but
-- for a done row of a 2xx answer that had no body (answer_body of no bytes, a workflow dispatch's
-- 204) inside the window: the proxy learns that its copy of an answer to gh failed only from a
-- write of the answer's body, so it gives that answer to the identical write rather than send it.
--
-- answer_status, answer_body and object_url are GitHub's answer to the attempt as the proxy kept
-- it (a body of at most 1 MiB, else none), which a joined write is answered with. first_sent and
-- last_sent are the attempt's first and latest send, and held_at the moment its holder took it,
-- each on the clock of the pod that wrote it. A row is deleted a day after its first send, by the
-- admission of a later write (no timer), through github_write_keys_first_sent.
--
-- It is a new table, so the release before this one, which knows nothing of it, runs as it did.
create table if not exists github_write_keys (
  attempt text primary key check (attempt ~ '^[0-9a-f]{16}$'),
  key bytea not null check (octet_length(key) = 32),
  enrollment_id uuid not null,
  session text not null,
  account text not null,
  method text not null,
  target text not null,
  class text not null check (class in ('marker', 'repeat_safe', 'unmarked')),
  state text not null check (state in ('sending', 'done', 'refused', 'unresolved', 'undelivered', 'lapsed')),
  first_sent timestamptz not null,
  last_sent timestamptz not null,
  holder text not null,
  held_at timestamptz not null,
  answer_status bigint,
  answer_body bytea check (octet_length(answer_body) <= 1048576),
  object_url text
);
create unique index if not exists github_write_keys_open on github_write_keys (key) where state in ('sending', 'unresolved', 'undelivered');
create index if not exists github_write_keys_first_sent on github_write_keys (first_sent);
create index if not exists github_write_keys_key on github_write_keys (key, last_sent);
