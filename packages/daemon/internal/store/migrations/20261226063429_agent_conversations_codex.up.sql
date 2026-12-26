-- Native Codex claims record their own harness in agent_conversations. The old check proves
-- every existing row meets the widened check. Install it without scanning the table while it
-- is locked. PostgreSQL still checks every new or updated row.
--
-- An earlier daemon reads harness as text and can still write its own harnesses. Its mirror
-- skips Codex rows. A rollback leaves the widened check, the Codex rows and the schema_version
-- entry in place so a later daemon can mirror them again.
--
-- It carries no way back.
alter table agent_conversations
  drop constraint agent_conversations_harness_check,
  add constraint agent_conversations_harness_check check (harness in ('omp', 'claude', 'codex')) not valid;
