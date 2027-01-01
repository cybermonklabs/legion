-- 20270101105141_outbox_task_check_failure.up.sql keeps a queued role message's task check failure
-- in its own column. The role message payload keeps the same shape for earlier daemons. Those
-- daemons clear send_fault on retry, so that column cannot retain the task check failure for a
-- later daemon. Existing rows start with this column null.
--
-- The ways back of 20261224031636 and 20261224031758 copy every outbox column from their kept rows.
-- Add the column to each archive that exists so those copies still work.
--
-- Run the transaction below with every daemon of the database stopped. It discards the stored task
-- check failures and preserves the queued messages. Deleting the version lets the next upgrade add
-- the column again.
--
-- begin;
-- alter table outbox drop column if exists task_check_failure;
-- alter table task_agent_launches drop column if exists prepared_task_brief;
-- alter table if exists task_branch_rows_removed drop column if exists task_check_failure;
-- alter table if exists daemon_task_writes_removed drop column if exists task_check_failure;
-- delete from schema_version where version = 20270101105141;
-- commit;
alter table outbox add column task_check_failure jsonb;
alter table if exists task_branch_rows_removed add column if not exists task_check_failure jsonb;
alter table if exists daemon_task_writes_removed add column if not exists task_check_failure jsonb;
alter table task_agent_launches add column if not exists prepared_task_brief jsonb;
