-- 20261228153533_task_take_outbox_position.up.sql — order a saved task take against a claim stop.
--
-- It carries no way back: older daemons ignore this nullable column. Keeping it preserves the positions
-- already saved when the daemon upgrades again.

alter table task_take_requests add column reserved_outbox_row bigint;
