-- pgmigrate:non-transactional
create index concurrently if not exists launcher_credentials_pod on launcher_credentials (pod_uid) where pod_uid is not null and revoked_at is null;
