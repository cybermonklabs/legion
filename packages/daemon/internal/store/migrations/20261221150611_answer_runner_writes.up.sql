-- A daemon restart does not establish that its sidecar stopped writing a session.
CREATE TABLE answer_runner_writes (
    claim_token text PRIMARY KEY
);
