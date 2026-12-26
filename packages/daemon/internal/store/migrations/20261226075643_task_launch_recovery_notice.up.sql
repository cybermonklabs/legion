-- A task launch reservation remembers the standalone recovery notice whose dead process it
-- replaces. The mark is written while the claim still holds that process's exact end, so it
-- outlives the claim write that advances the generation and clears that end. A reservation that
-- replaces no recovery notice keeps the empty string, which authorizes nothing.
--
-- begin;
-- alter table task_agent_launches drop column recovery_notice;
-- delete from schema_version where version = 20261226075643;
-- commit;
alter table task_agent_launches add column recovery_notice text not null default '';
