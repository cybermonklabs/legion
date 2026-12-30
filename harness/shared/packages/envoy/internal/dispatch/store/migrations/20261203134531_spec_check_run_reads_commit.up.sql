-- pgmigrate:non-transactional
-- replaces: 20261203134531_spec_check_run_reads_commit.up.sql sha256:32b38a90026cf5f2f39096c06adba6c84282a2a0a2640b9d29f663d8c6c31e50
-- replaces: 20261203134531_spec_check_run_reads_commit.up.sql sha256:e5701fc0095f9665edb600bfd6726e5899cb1640d78191db7e419f8a2256fc47
-- replaces: 20261203134531_spec_check_run_reads_commit.up.sql sha256:d073ae4cbc565b906481ebd7ac28aabefe55b2f87e0bbe425751b2e6b57a1d34
-- The index behind run_reads, the member GET /api/v1/projects/{key}/results answers beside the
-- results of a project at a commit: every read Dispatch recorded of a CI-results run of that
-- project at that commit (specresults.ReadsAt, `where project_key = $1 and head_sha = $2`).
--
-- By hand, `20261203134531_spec_check_run_reads_commit.down.sql` drops the index concurrently and
-- keeps the version row, so no boot builds it again; its `.up.sql` statement run by hand does.
create index concurrently if not exists spec_check_run_reads_project_commit
    on spec_check_run_reads (project_key, head_sha);
