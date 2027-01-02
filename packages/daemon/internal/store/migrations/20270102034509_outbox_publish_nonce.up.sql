-- 20270102034509_outbox_publish_nonce.up.sql — the nonce of a state or worker row's publication id, which the
-- row's first claim writes (record's claimRowSQL) before the daemon publishes the row to Envoy's
-- stream, so that each retry goes out under the same id. It is null on every other row, and on a
-- row that waits now until its next claim.
--
-- The release before this one names each column of outbox that it reads and writes, so it leaves
-- this one alone. The two tables that keep removed outbox rows whole get the column too, because
-- the way back of each puts its rows back under every column that outbox has.
--
-- Stop every daemon sharing the database before running the way back. A row sent before it and sent
-- again after the roll-forward gets a new nonce, and the stream then holds two copies under one
-- dedupe key, which the readers of both lanes read as one.
--
-- begin;
-- alter table if exists task_branch_rows_removed drop column if exists publish_nonce;
-- alter table if exists daemon_task_writes_removed drop column if exists publish_nonce;
-- alter table outbox drop column if exists publish_nonce;
-- delete from schema_version where version = 20270102034509;
-- commit;
alter table outbox add column publish_nonce text;
alter table if exists task_branch_rows_removed add column if not exists publish_nonce text;
alter table if exists daemon_task_writes_removed add column if not exists publish_nonce text;
