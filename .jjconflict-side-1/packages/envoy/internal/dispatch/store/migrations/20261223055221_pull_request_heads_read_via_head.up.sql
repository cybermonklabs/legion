-- pgmigrate:non-transactional
-- 20261223055221_pull_request_heads_read_via_head.up.sql
--
-- The index behind check_states_owe_commit's arm for a pull request of a fork's parent
-- (20261223055229_check_states_owe_commit): the open rows whose head is a commit, among the rows
-- learned through a fork (read_via), whose repository key is the parent's while the commit's is the
-- fork's, so the read of the CI record's repository and commit cannot reach them by
-- pull_request_heads_repo_head. Only such rows carry read_via, so the index holds few entries.
--
-- It is built `concurrently`, outside the runner's transaction, because pull_request_heads is the
-- table every pull request write writes: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists pull_request_heads_read_via_head
    on pull_request_heads (head_sha) where read_via is not null;
