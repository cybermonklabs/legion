-- Keep provider identity on flow observations and credits across a repository rename.
--
-- It carries no way back: the older daemon can use this schema, while reversing the change would
-- discard the evidence that identifies previously credited pulls.

alter table flow_runs
    add column delivery_pr_repository_id bigint,
    add column delivery_pr_id bigint,
    add column delivery_pr_merge text,
    add constraint flow_runs_delivery_pr_identity check (
        (delivery_pr_repository_id is null and delivery_pr_id is null)
        or (delivered_at is not null and delivery_pr_repository_id is not null and delivery_pr_repository_id > 0
            and delivery_pr_id is not null and delivery_pr_id > 0)
    );

create unique index flow_runs_delivery_provider_identity
    on flow_runs (project, issue, delivery_pr_repository_id, delivery_pr_id)
    where delivery_pr_id is not null;

drop index flow_runs_delivery;
create unique index flow_runs_delivery
    on flow_runs (project, issue, lower(delivery_pr_repo), delivery_pr_number)
    where delivered_at is not null and delivery_pr_id is null and delivery_pr_merge is null;

create unique index flow_runs_delivery_unidentified_merge
    on flow_runs (project, issue, delivery_pr_number, delivery_pr_merge)
    where delivered_at is not null and delivery_pr_id is null and delivery_pr_merge is not null;

alter table flow_merge_observations
    add column repository_id bigint,
    add column pull_id bigint,
    add column merge_sha text,
    add constraint flow_merge_observations_identity check (
        (repository_id is null and pull_id is null)
        or (repository_id is not null and repository_id > 0 and pull_id is not null and pull_id > 0)
    );

create table flow_merge_identity_observations (
    project text not null,
    repository_id bigint not null check (repository_id >= 0),
    pull_id bigint not null check (pull_id >= 0),
    repo text not null check (repo = lower(repo)),
    number integer not null,
    issue text not null,
    first_recorded_at timestamptz not null,
    merge_sha text not null,
    check ((repository_id = 0) = (pull_id = 0)),
    check (pull_id > 0 or merge_sha <> ''),
    primary key (project, repository_id, pull_id, repo, number, merge_sha, issue)
);

create index flow_merge_identity_observations_by_merge
    on flow_merge_identity_observations (project, number, merge_sha, issue)
    where merge_sha <> '';

create index flow_merge_identity_observations_by_spelling
    on flow_merge_identity_observations (project, repo, number);

create trigger flow_merge_identity_observations_tree_fence
    after insert or update or delete on flow_merge_identity_observations
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_merge_identity_observations_truncate_fence
    before truncate on flow_merge_identity_observations
    for each statement execute function legion_tree_fence();
