-- 20270102054225_review_assignment_authority.up.sql records a review assignment's identity
-- and GitHub target before any approval can be attributed to it. Each new submission holds its
-- original assignment, and a prepared approval holds its original GitHub actor. Historical rows
-- have no proof until a writer records it before an approval.
--
-- The previous daemon reads only the columns it names. Keep the new columns across rollback
-- so the next daemon can still distinguish a replay and recover an approval. With the daemon
-- stopped, remove the version row so roll-forward reapplies the schema.
--
-- delete from schema_version where version = 20270102054225;
alter table issues add column if not exists retained_review_assignment_history jsonb not null default '{}'::jsonb;

alter table submitted_reviews add column if not exists original_assignment jsonb;
alter table submitted_reviews add column if not exists approval_actor text not null default '';
