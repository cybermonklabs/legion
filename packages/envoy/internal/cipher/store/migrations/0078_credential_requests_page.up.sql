-- pgmigrate:non-transactional
-- A page of an approver's pending list reads the approver's records newest first and stops at the
-- page's size. The index serves every read credential_requests_approver serves; that one stays while
-- a broker from before this migration can run.
create index concurrently if not exists credential_requests_page on credential_requests (approver, created_at desc, id desc);
