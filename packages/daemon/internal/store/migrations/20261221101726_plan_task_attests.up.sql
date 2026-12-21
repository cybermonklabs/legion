-- Null keeps the default target selection for plans written without attests.
-- This migration carries no way back: the previous daemon ignores this column, and dropping it
-- would lose the owner's explicit selection when the new daemon starts again.
alter table plan_tasks add column attests text[];
