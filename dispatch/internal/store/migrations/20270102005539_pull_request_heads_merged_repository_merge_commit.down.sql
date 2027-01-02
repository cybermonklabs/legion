-- Run by hand, outside a transaction: DROP INDEX CONCURRENTLY refuses to run inside one, and no
-- runner applies a rollback script. Each step back from a merged pull request then reads more rows.
drop index concurrently if exists pull_request_heads_merged_repository_merge_commit;
