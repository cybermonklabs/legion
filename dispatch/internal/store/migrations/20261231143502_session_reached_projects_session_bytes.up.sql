-- pgmigrate:non-transactional
-- 20261231143502_session_reached_projects_session_bytes.up.sql
--
-- The index behind the read of which agents of a list a caller sees (access.RosterSessionsSQL):
-- the projects that each of the sessions reached and its person has lost.
-- It holds the ids by their bytes, goes out before the read that needs it, and is built
-- `concurrently`, each for the reason that 20261231143500 gives.
create index concurrently if not exists session_reached_projects_session_bytes
    on public.session_reached_projects (session_id collate "C", project_key);
