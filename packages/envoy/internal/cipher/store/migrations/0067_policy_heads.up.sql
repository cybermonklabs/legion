-- Each broker that shares the database keeps a policy head of its own, keyed by the origin of its
-- BROKER_PUBLIC_URL: a broker decides, reuses and releases only what is signed for its own address,
-- so its fence never needs another broker's head, and two brokers whose policy configurations
-- differ both start. A broker makes its row at its first commit. policy_head, the one head of the
-- release before this one, stays as it is, so that release reads and commits it while a roll
-- replaces it; this release reads it nowhere.
create table policy_heads (
  broker text primary key,
  revision bigint references policy_revisions(revision),
  validated_revision bigint references policy_revisions(revision),
  validated_at timestamptz,
  check ((validated_revision is null) = (validated_at is null))
);

-- The broker whose head committed each revision. A revision the release before this one committed
-- names none.
alter table policy_revisions add column broker text;
