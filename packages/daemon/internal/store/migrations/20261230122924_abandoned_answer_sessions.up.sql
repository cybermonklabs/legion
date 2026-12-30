-- A mixed answer can finish after another two sessions held the claim.
-- Keep the last known abandonment on upgrade and all subsequent ones.
-- This migration carries no way back.
CREATE TABLE abandoned_answer_sessions (
    claim text NOT NULL,
    issue text NOT NULL,
    role text NOT NULL,
    session text NOT NULL,
    PRIMARY KEY (claim, issue, role, session)
);

INSERT INTO abandoned_answer_sessions (claim, issue, role, session)
SELECT token, issue, role, abandoned_session->>'session' FROM claims
WHERE issue <> '' AND abandoned_session->>'session' <> ''
    AND session IS DISTINCT FROM abandoned_session->>'session';
