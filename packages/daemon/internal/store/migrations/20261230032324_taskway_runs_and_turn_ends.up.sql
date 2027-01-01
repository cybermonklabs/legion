-- 20261230032324_taskway_runs_and_turn_ends.up.sql — the daemon's record of an agent whose program the launcher runs.
--
-- taskway_turn_ends holds the ends of turns as the launcher sent them. Session and turn are the key,
-- because the launcher sends an end again until it has the daemon's answer.
--
-- Both tables carry the write fence of the claim's tree, as each table with a claim's rows does
-- (record/fence_test.go). It refuses a write only in a transaction that holds other trees.
--
-- Run the way back with every daemon sharing the database stopped, in reverse recorded application
-- order (docs/kubernetes/the-ways-back-a-rollback-runs.md). It drops both tables with what they hold,
-- and deletes this version from schema_version so a roll forward applies it again.
--
-- begin;
-- drop table if exists taskway_turn_ends;
-- drop table if exists taskway_runs;
-- delete from schema_version where version = 20261230032324;
-- commit;
create table taskway_runs (
  claim_token text primary key references claims (token) on delete cascade,
  generation bigint not null,
  recorded_at timestamptz not null
);
create trigger taskway_runs_tree_fence after insert or update or delete on taskway_runs
  for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger taskway_runs_truncate_fence before truncate on taskway_runs
  for each statement execute function legion_tree_fence();

create table taskway_turn_ends (
  session text not null,
  turn text not null,
  claim_token text not null references claims (token) on delete cascade,
  generation bigint not null,
  number bigint not null,
  record jsonb not null,
  recorded_at timestamptz not null,
  primary key (session, turn)
);

create index taskway_turn_ends_claim_token on taskway_turn_ends (claim_token);
create trigger taskway_turn_ends_tree_fence after insert or update or delete on taskway_turn_ends
  for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger taskway_turn_ends_truncate_fence before truncate on taskway_turn_ends
  for each statement execute function legion_tree_fence();
