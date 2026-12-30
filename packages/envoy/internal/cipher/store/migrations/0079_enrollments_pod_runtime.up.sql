-- pgmigrate:non-transactional
create index concurrently if not exists enrollments_pod_runtime on enrollments (runtime_id) where kind = 'pod' and (revoked_at is null or dormant_since is not null);
