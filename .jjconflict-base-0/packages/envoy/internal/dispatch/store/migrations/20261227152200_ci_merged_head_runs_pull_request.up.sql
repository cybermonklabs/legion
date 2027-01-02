-- pgmigrate:non-transactional
-- A pull request whose keys change must find the check runs of its merged head, which name it by its number.
create index concurrently if not exists ci_merged_head_runs_pull_request
    on public.ci_merged_head_runs (pull_request);
