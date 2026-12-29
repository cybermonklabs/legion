-- A replacement is unconfirmed before HTTP starts, without forgetting the previous run's
-- identity. Queue stays can still preserve that run, and summary retries still PATCH it.
alter table merge_window_verdicts add column confirmed boolean not null default true;

-- The existing rolling-budget reservation also journals a possible external write. An
-- unresolved request survives its lease session and process. A received run id proves the
-- request finished, but only a subsequent observation can retire a stale session's intent.
-- observe_after = infinity retains a non-subject head's intent without polling it.
-- Exact subject reentry makes it due again; the existing closed-head retention removes it.
alter table merge_window_post_attempts
    add column repo text not null default '',
    add column head_sha text not null default '',
    add column unresolved boolean not null default false,
    add column creates_run boolean not null default false,
    add column received_run_id bigint not null default 0,
    add column observe_after timestamptz;
create index merge_window_post_attempts_unresolved
    on merge_window_post_attempts (repo, head_sha) where unresolved;
