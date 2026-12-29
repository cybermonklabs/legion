-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and the newest event under each priority of the priorities read (api/priority_queries.go)
-- then reads every row of each live priority, with the same answer. The version row stays, so no
-- boot builds the index again; 20261218171514_priority_members_newest.up.sql's statement, run by
-- hand, does.
drop index concurrently if exists priority_members_newest;
