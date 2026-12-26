create table pull_request_merge_dependencies (
    issue text not null references issues(key) on delete cascade,
    repo text not null,
    number integer not null check (number > 0),
    primary key (issue, repo, number)
);

create index pull_request_merge_dependencies_by_pull
    on pull_request_merge_dependencies (repo, number);

create trigger pull_request_merge_dependencies_tree_fence after insert or update or delete on pull_request_merge_dependencies
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger pull_request_merge_dependencies_truncate_fence before truncate on pull_request_merge_dependencies
    for each statement execute function legion_tree_fence();
