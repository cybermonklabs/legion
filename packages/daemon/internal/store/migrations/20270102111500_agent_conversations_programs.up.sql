-- A conversation of a program that agent_programs names records that name as its harness. The check takes any name of
-- that form, and still refuses what no setting can name. The old check proves every existing row meets the new one.
-- Install it without scanning the table while it is locked. PostgreSQL still checks every new or updated row.
--
-- An earlier daemon reads harness as text and can still write its own harnesses. Its mirror skips the rows of such a
-- program. A rollback leaves the wider check, those rows and the schema_version entry in place so a later daemon can
-- mirror them again.
--
-- It carries no way back.
alter table agent_conversations
  drop constraint agent_conversations_harness_check,
  add constraint agent_conversations_harness_check check (harness ~ '^[a-z][a-z0-9_]{0,39}$') not valid;
