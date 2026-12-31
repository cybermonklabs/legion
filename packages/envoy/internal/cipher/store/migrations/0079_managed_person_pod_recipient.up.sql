alter table launcher_credentials add column managed_recipient jsonb;
alter table enrollments add column managed_recipient jsonb;
alter table enrollments add column legacy_pod_created_at timestamptz;
alter table requests add column launch_binding jsonb;
