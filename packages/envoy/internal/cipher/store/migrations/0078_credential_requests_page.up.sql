-- pgmigrate:non-transactional
-- A page of an approver's pending list reads the approver's records newest first and stops at the
-- page's size. A broker from before this migration reads by the approver alone, which this index
-- serves as credential_requests_approver does.
create index concurrently if not exists credential_requests_page on credential_requests (approver, created_at desc, id desc);
