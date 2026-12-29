-- Each project's GitHub repository id for each repository name it names (its default repository
-- or an issue's own), read from GitHub's repository answer (GET /repos/{owner}/{repo},
-- RefreshRepositoryBranches) and never changed once recorded: a rename keeps the id, and a
-- repository that later takes the name is another. A null id records a read that named none.
-- Attribution holds an issue for a pull request only when the pull's repository id is the one the
-- issue's project recorded here for the issue's repository (attributionHeld).
create table project_repository_ids (
    project text not null,
    repo text not null check (repo <> '' and repo = lower(repo)),
    repository_id bigint check (repository_id > 0),
    recorded_at timestamptz not null default now(),
    primary key (project, repo)
);
