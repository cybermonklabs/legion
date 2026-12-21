-- Keep a step's optional plan ID and document version beside its queued payload and its kept
-- start. Older daemons strictly decode the outbox payload, and the roll-forward migration can
-- copy the kept start into that payload. Neither JSON changes. Old inserts leave step_plan null.
--
-- It carries no way back.
alter table outbox add column step_plan jsonb;
alter table step_starts add column step_plan jsonb;
