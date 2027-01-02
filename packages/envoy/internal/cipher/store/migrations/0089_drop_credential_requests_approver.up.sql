-- pgmigrate:non-transactional
-- credential_requests_page starts with the same column and serves the same reads.
drop index concurrently if exists credential_requests_approver;
