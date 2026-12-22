-- packages/envoy/internal/cipher/store/migrations/0068_policy_replicas.up.sql
-- policy_replicas holds one row per broker process: the address callers reach it at (serves, its
-- BROKER_PUBLIC_URL) and the profile generation, profile-file digest and configuration digest of
-- its immutable profile file and configuration. A commit of a higher profile generation than the
-- head's waits while an address has a live row of a lower generation and none of the candidate's
-- (store CommitPolicyRevision), so a roll that changes the profiles or the configuration never
-- leaves an address whose every process is behind a head it cannot reach. Two Deployments in two
-- clusters share this database at two addresses, and each rolls on its own schedule.
--
-- A process writes its row once its first complete load has built a set (store
-- BeatPolicyReplica) and beats it from then on; seen_at moves to the database's clock at each beat
-- and never backward, so the processes of two clusters are compared on one clock. A row counts
-- while seen_at + live_for is not past. A process that stops deletes its row, and each beat deletes
-- rows an hour past their own live_for, so a process that died leaves its row that long at most.
create table policy_replicas (
  process text primary key check (process <> ''),
  serves text not null,
  profile_generation bigint not null check (profile_generation >= 0),
  profile_file_digest text not null,
  configuration_digest text not null,
  seen_at timestamptz not null,
  live_for interval not null
);
