alter table session_attempts add column completed_at timestamptz;

create index session_attempts_completed on session_attempts (completed_at)
    where state in ('wanted', 'starting', 'running', 'waiting') and completed_at is not null;
