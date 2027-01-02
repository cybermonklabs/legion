-- Keep workflow launch information beside its queued failure. Older publishers skip
-- the new event kind and can still read and publish legacy failures after rollback.
alter table outbox
    add column role_failure_task jsonb,
    add column role_failure_detail bytea;
