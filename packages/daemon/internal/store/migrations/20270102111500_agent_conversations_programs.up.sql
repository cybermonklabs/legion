-- A conversation of a program that agent_programs names records that name as its harness, so the table no longer
-- lists the names. The daemon's configuration, its mirror and the Envoy listener each refuse a name of another form.
--
-- An earlier daemon writes only omp, claude and codex. It reads harness as text, its mirror skips the rows of any other
-- program, and its answer loop opens only conversations of omp. A rollback leaves those rows and the schema_version
-- entry in place, so a later daemon mirrors them again.
--
-- It carries no way back.
alter table agent_conversations drop constraint agent_conversations_harness_check;
