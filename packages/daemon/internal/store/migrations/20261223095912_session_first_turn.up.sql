-- Way back, with every daemon sharing this database stopped: keep the first-turn
-- receipts and their index. The E1 session-attempt migration already owns both.
--
-- begin;
-- delete from schema_version where version = 20261223095912;
-- commit;

alter table session_attempts add column if not exists first_turn_sent_at timestamptz;

create index if not exists session_attempts_first_turn_due on session_attempts (issue_key, receipt_at)
    where state = 'running' and request_id is not null and first_turn_sent_at is null;
