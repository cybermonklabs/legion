-- pgmigrate:non-transactional
-- replaces: 20261210003351_events_issue_person_events.up.sql sha256:c5f84a6220f1143e0589f128f76ef573e45b5b301ab586025ddfd14a4b07cbe2
-- replaces: 20261210003351_events_issue_person_events.up.sql sha256:730c6c5930a8c058545d63b9939610050b0fb1e398e042c426a4c255a00a4422
-- Serves sessionWritesSinceHumanQuery when it looks up the newest event a person wrote on the issue.
create index concurrently if not exists events_issue_person_events
    on events (issue_key, id)
    where actor->>'kind' = 'user' and issue_key is not null;
