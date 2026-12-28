-- A daemon restart does not establish that its sidecar stopped writing a session.
-- A rollback cannot forget pending writers: a worker could then run concurrently.
-- This migration carries no way back.
CREATE TABLE answer_runner_writes (
    claim_token text PRIMARY KEY
);
