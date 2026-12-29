-- 20261217175329_check_states_sha256_heads.up.sql
--
-- check_states and check_state_sets admit the head of a SHA-256 repository: 64 lowercase hex
-- digits, beside a SHA-1 repository's 40. The settler stores each head of a pull_request_heads or
-- pull_request_former_heads row it reads, and GitHub names a SHA-256 repository's commit in 64
-- digits, so a 40-digit check refuses every settle of an issue with a pull request there.
--
-- A widening: every row the old check admits, the new one admits, so the release before this one,
-- which reads and writes the same columns, rolls beside this one. Each subcommand is
-- catalog-only: the drop without cascade, and the check added not valid, which scans no stored
-- row and still refuses every row written after it. The runner applies the migration in one
-- transaction, so ACCESS EXCLUSIVE on check_states is held from its alter until the commit,
-- through the wait for check_state_sets, under the runner's lock_timeout and statement_timeout.
-- The settler takes the two tables in the same order (its publish reads check_states before
-- check_state_sets), so a settle and this migration cannot deadlock: at worst the migration waits
-- for a settle in flight. No validation is needed later, since the replaced check is narrower.
alter table check_states
    -- squawk-ignore ban-drop-constraint
    drop constraint check_states_head_sha_check,
    add constraint check_states_head_sha_check
        check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;

alter table check_state_sets
    -- squawk-ignore ban-drop-constraint
    drop constraint check_state_sets_head_sha_check,
    add constraint check_state_sets_head_sha_check
        check (head_sha ~ '^([0-9a-f]{40}|[0-9a-f]{64})$') not valid;
