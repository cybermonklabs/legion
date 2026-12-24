-- This migration carries no way back. Older releases name the columns they use.
-- Leave the column in place to preserve the plan's explicit choice on roll-forward.

alter table plan_tasks add column does_not_merge boolean not null default false;
