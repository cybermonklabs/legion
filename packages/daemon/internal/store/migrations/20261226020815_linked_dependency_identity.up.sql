-- Carry dependency designations across issues only when GitHub supplied the same pull request ID.
--
-- It carries no way back: dropping the tables would erase confirmed pull request identities.
create table github_pull_request_merge_dependencies (
    github_pull_id bigint primary key check (github_pull_id > 0),
    number integer not null check (number > 0)
);

create index github_pull_request_merge_dependencies_by_number
    on github_pull_request_merge_dependencies (number);

create table pull_request_merge_dependency_ids (
    issue text not null references issues(key) on delete cascade,
    repo text not null,
    number integer not null check (number > 0),
    github_pull_id bigint not null check (github_pull_id > 0),
    primary key (issue, github_pull_id)
);

create trigger pull_request_merge_dependency_ids_tree_fence after insert or update or delete on pull_request_merge_dependency_ids
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger pull_request_merge_dependency_ids_truncate_fence before truncate on pull_request_merge_dependency_ids
    for each statement execute function legion_tree_fence();

create table pull_request_link_identities (
    issue text not null references issues(key) on delete cascade,
    repo text not null,
    number integer not null check (number > 0),
    github_pull_id bigint not null check (github_pull_id > 0),
    primary key (issue, repo, number)
);

create trigger pull_request_link_identities_tree_fence after insert or update or delete on pull_request_link_identities
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger pull_request_link_identities_truncate_fence before truncate on pull_request_link_identities
    for each statement execute function legion_tree_fence();

create view verified_pull_request_merge_dependencies as
    select issue, repo, number from pull_request_merge_dependencies
    union
    select d.issue, d.repo, d.number from pull_request_merge_dependency_ids d
    where not exists (
        select 1 from pull_request_link_identities seen
        where (seen.issue, seen.repo, seen.number) = (d.issue, d.repo, d.number)
            and seen.github_pull_id <> d.github_pull_id)
    union
    select seen.issue, seen.repo, seen.number from pull_request_link_identities seen
    where exists (select 1 from github_pull_request_merge_dependencies d where d.github_pull_id = seen.github_pull_id);
