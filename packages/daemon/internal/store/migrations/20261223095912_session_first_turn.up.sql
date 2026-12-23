alter table session_attempts add column first_turn_sent_at timestamptz;

create index session_attempts_first_turn_due on session_attempts (issue_key, receipt_at)
    where state = 'running' and request_id is not null and first_turn_sent_at is null;
