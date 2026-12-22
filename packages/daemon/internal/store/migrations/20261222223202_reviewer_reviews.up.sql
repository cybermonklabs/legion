-- This migration carries no way back: older releases do not read or write
-- reviewer_reviews, so the column can stay in place when the daemon rolls back.
alter table pull_requests add column reviewer_reviews jsonb;
