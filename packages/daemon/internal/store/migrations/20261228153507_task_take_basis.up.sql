-- It carries no way back: older daemons ignore the column, and dropping it would lose
-- the dependency evidence recorded for a take that still owes its reply.
alter table task_take_requests add column if not exists take_basis jsonb;
