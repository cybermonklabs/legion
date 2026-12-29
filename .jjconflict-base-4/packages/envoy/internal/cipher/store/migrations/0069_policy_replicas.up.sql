-- packages/envoy/internal/cipher/store/migrations/0069_policy_replicas.up.sql
-- A commit of a higher profile generation than the head's moves every process still at a lower
-- one behind a head it cannot reach, and such a process refuses every decision. Two Deployments
-- in two clusters can share this database at two addresses and roll on their own schedules, so
-- such a commit waits until every address callers reach has a process ready to serve the very
-- snapshot it commits (store CommitPolicyRevision).
--
-- policy_addresses holds each address (serves, the origin of a process's BROKER_PUBLIC_URL) a
-- process has served this database at. An address stays until an operator retires it
-- (store RetirePolicyAddress, `envoy-broker policy-addresses --retire`): a process that stops, or
-- whose row ages out, takes no address off the list.
--
-- policy_replicas holds one row per process that can serve: written once everything of its start
-- that can fail has succeeded, just before it serves (store BeatPolicyReplica), with the profile
-- generation, profile-file digest and configuration digest of its immutable profile file and
-- configuration, and the snapshot digest of the load it holds ready or serves (empty while it
-- prepares a new one, store WithdrawPolicyCandidacy). serving turns true once the process's API
-- answers its own readiness check, and false again when it begins to drain: a process behind the
-- head drops out of readiness only once a serving process of the head's identity is at its own
-- address (cmd/cipherd policyReplica). Its process beats
-- the row from then on; seen_at moves to the database's clock at each beat and never backward, so
-- the processes of two clusters are compared on one clock, and a row is live while
-- seen_at + live_for is not past. A process that stops deletes its row, and each beat deletes other
-- rows an hour past their own live_for, so a process that died leaves its row that long at most.
create table policy_addresses (
  serves text primary key check (serves <> ''),
  registered_at timestamptz not null
);

create table policy_replicas (
  process text primary key check (process <> ''),
  serves text not null references policy_addresses (serves) on delete cascade,
  profile_generation bigint not null check (profile_generation >= 0),
  profile_file_digest text not null,
  configuration_digest text not null,
  snapshot_digest text not null,
  serving boolean not null,
  seen_at timestamptz not null,
  live_for interval not null
);
create index policy_replicas_serves on policy_replicas (serves);
