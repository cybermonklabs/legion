-- pgmigrate:non-transactional
-- The end of a pod finds the pod's enrollments by its uid, and no other index begins with it.
create index concurrently if not exists enrollments_endable_pod on enrollments (runtime_id)
  where kind = 'pod' and (revoked_at is null or dormant_since is not null);
