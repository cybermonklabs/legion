-- The older daemon does not read this record and can run with it in place.
-- Way back, with all daemons sharing the database stopped, discards the recorded run history:
--
-- begin;
-- drop table if exists flow_repo_renames;
-- drop table if exists flow_pre_record_ended;
-- drop table if exists flow_unseeded;
-- drop table if exists flow_legacy_repos;
-- drop table if exists flow_boots;
-- drop table if exists flow_merge_observations;
-- drop table if exists flow_runs;
-- delete from schema_version where version = 20261223063823;
-- commit;

create table flow_runs (
    id bigserial primary key,
    project text not null,
    issue text not null,
    began_at timestamptz not null,
    began_by text not null check (began_by in ('admission', 'resume', 'force', 'seed')),
    ended_at timestamptz,
    ended_by text,
    delivered_at timestamptz,
    delivery_repo text,
    delivery_pr_repo text,
    delivery_pr_number integer,
    check ((ended_at is null) = (ended_by is null)),
    check ((delivered_at is null and delivery_repo is null and delivery_pr_repo is null and delivery_pr_number is null)
        or (delivered_at is not null and delivery_repo is not null and delivery_pr_repo is not null and delivery_pr_number is not null))
);

create unique index flow_runs_open_issue on flow_runs (project, issue) where ended_at is null;
create index flow_runs_issue_history on flow_runs (project, issue);

create unique index flow_runs_delivery on flow_runs (project, issue, lower(delivery_pr_repo), delivery_pr_number)
    where delivered_at is not null;
create index flow_runs_delivery_window on flow_runs (project, delivered_at) where delivered_at is not null;

create table flow_merge_observations (
    project text not null,
    repo text not null check (repo = lower(repo)),
    number integer not null,
    issue text not null,
    first_recorded_at timestamptz not null,
    primary key (project, repo, number)
);

create table flow_boots (
    project text primary key,
    first_boot_at timestamptz not null
);

create table flow_legacy_repos (
    project text not null references flow_boots(project) on delete cascade,
    repo text not null,
    primary key (project, repo)
);

create table flow_unseeded (
    project text not null references flow_boots(project) on delete cascade,
    issue text not null,
    primary key (project, issue)
);

create table flow_pre_record_ended (
    project text not null,
    issue text not null,
    ended_at timestamptz not null,
    primary key (project, issue)
);
create trigger flow_pre_record_ended_tree_fence after insert or update or delete on flow_pre_record_ended
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_pre_record_ended_truncate_fence before truncate on flow_pre_record_ended
    for each statement execute function legion_tree_fence();

create trigger flow_runs_tree_fence after insert or update or delete on flow_runs
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_runs_truncate_fence before truncate on flow_runs
    for each statement execute function legion_tree_fence();
create trigger flow_merge_observations_tree_fence after insert or update or delete on flow_merge_observations
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_merge_observations_truncate_fence before truncate on flow_merge_observations
    for each statement execute function legion_tree_fence();
create trigger flow_unseeded_tree_fence after insert or update or delete on flow_unseeded
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger flow_unseeded_truncate_fence before truncate on flow_unseeded
    for each statement execute function legion_tree_fence();
create trigger flow_boots_tree_fence after insert or update or delete on flow_boots
    for each row execute function legion_tree_fence('exclusive');
create trigger flow_boots_truncate_fence before truncate on flow_boots
    for each statement execute function legion_tree_fence();
create trigger flow_legacy_repos_tree_fence after insert or update or delete on flow_legacy_repos
    for each row execute function legion_tree_fence('exclusive');
create trigger flow_legacy_repos_truncate_fence before truncate on flow_legacy_repos
    for each statement execute function legion_tree_fence();

create table flow_repo_renames (
    project text not null,
    old_repo text not null,
    current_repo text not null,
    primary key (project, old_repo)
);
create trigger flow_repo_renames_tree_fence after insert or update or delete on flow_repo_renames
    for each row execute function legion_tree_fence('exclusive');
create trigger flow_repo_renames_truncate_fence before truncate on flow_repo_renames
    for each statement execute function legion_tree_fence();
