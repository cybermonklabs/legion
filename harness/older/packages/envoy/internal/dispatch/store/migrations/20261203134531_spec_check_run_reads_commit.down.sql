-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Nothing depends on this index, so it can be dropped on its
-- own, and GET /api/v1/projects/{key}/results then reads spec_check_run_reads with no index again,
-- the whole table for each read of its run_reads. The version row stays, so no boot builds the
-- index again; 20261203134531_spec_check_run_reads_commit.up.sql's statement, run by hand, does.
drop index concurrently if exists spec_check_run_reads_project_commit;
