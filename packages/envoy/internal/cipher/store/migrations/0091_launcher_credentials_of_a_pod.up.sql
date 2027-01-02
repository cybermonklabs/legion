-- pgmigrate:non-transactional
-- The end of a pod finds the pod's machine logins by its uid, and no other index begins with it.
create index concurrently if not exists launcher_credentials_live_pod on launcher_credentials (pod_uid)
  where pod_uid is not null and revoked_at is null;
