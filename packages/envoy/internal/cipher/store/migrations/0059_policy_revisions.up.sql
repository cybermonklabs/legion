-- packages/envoy/internal/cipher/store/migrations/0059_policy_revisions.up.sql
-- Complete observed snapshots are immutable records. The one head row serializes initialization
-- and publication; the observation is updated only by a successful full load. These additions
-- preserve every read and write of the preceding build. Existing requests retain a null revision.
create table policy_revisions (
  revision bigint generated always as identity primary key,
  snapshot_digest text not null,
  profile_generation bigint not null check (profile_generation >= 0),
  profile_file_digest text not null,
  configuration_digest text not null,
  descriptor_version integer not null,
  snapshot jsonb not null
);

create table policy_head (
  singleton boolean primary key check (singleton),
  revision bigint references policy_revisions(revision),
  validated_revision bigint references policy_revisions(revision),
  validated_at timestamptz,
  check ((validated_revision is null) = (validated_at is null))
);
insert into policy_head (singleton) values (true);

alter table requests add column policy_revision bigint references policy_revisions(revision);
