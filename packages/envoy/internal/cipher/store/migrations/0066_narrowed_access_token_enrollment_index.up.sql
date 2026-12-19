-- pgmigrate:non-transactional
-- The end of an enrollment deactivates the read tokens cut from the tokens traded for it (0064's
-- end_enrollment_tokens). This partial index matches that predicate. The concurrent build leaves
-- token writes running during deployment.
create index concurrently if not exists oauth_narrowed_access_tokens_enrollment on oauth_narrowed_access_tokens (enrollment_id) where enrollment_id is not null;
