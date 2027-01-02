-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- The delivery measures read the pull requests that one deploy shipped, and so does the delete of a deploy.
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_deploy
    on public.delivery_pull_requests (deploy_id)
    where deploy_id is not null;
-- Whether a hidden project names a repository must take one search of public.delivery_pull_requests, however many rows name it.
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_repo_project
    on public.delivery_pull_requests ((lower(repo)), (split_part(issue_key, '-', 1)))
    where issue_key is not null;
