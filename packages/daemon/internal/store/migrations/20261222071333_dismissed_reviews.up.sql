-- Keep dismissals independently of the submission order: only the submission carries the
-- facts that tell whether the review would decide the round. Older daemons ignore this column.
alter table pull_requests add column dismissed_review_ids bigint[] not null default '{}';
