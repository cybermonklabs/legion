-- packages/envoy/internal/cipher/store/migrations/20261208043758_policy_loader_periods.up.sql
-- The scheduled policy loader's durable period, one row per period length: the period the row
-- describes (its length and its UTC start, aligned to the Unix epoch), the attempt that last claimed
-- it, the process that holds that attempt, when its claim lapses by PostgreSQL's clock, the
-- attempt's number within the period, the shared retry time a known failure set, and whether an
-- attempt served the period. It is scheduling state alone: no policy, digest, revision or
-- validation time, which only policy_head holds. A claim at a later period replaces the row, so it
-- needs no pruning. The claim transaction takes the policy-loader advisory class before the row
-- (internal/cipher/store/advisory); the guarded revision commit marks it served under the head's
-- lock (store.CommitPolicyRevision). The table is new, so the previous release reads and writes
-- nothing of it.
create table policy_loader_periods (
  period_seconds bigint primary key check (period_seconds > 0),
  period_start timestamptz not null,
  attempt_id uuid not null,
  claimant_id uuid not null,
  claim_until timestamptz not null,
  attempt_number bigint not null check (attempt_number > 0),
  retry_at timestamptz,
  served boolean not null default false
);
