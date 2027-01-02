-- begin;
-- drop table task_stop_cut_scopes;
-- drop table task_stop_cuts;
-- delete from schema_version where version = 20270102050802;
-- commit;
create table task_stop_cuts (
    issue text not null,
    stop_event bigint not null check (stop_event > 0),
    bindings_captured boolean not null,
    completed_at timestamptz,
    primary key (issue, stop_event)
);

create table task_stop_cut_scopes (
    issue text not null,
    stop_event bigint not null,
    claim_token text not null,
    process_generation bigint not null check (process_generation > 0),
    primary key (issue, stop_event, claim_token, process_generation),
    foreign key (issue, stop_event) references task_stop_cuts(issue, stop_event) on delete cascade
);

create trigger task_stop_cuts_tree_fence after insert or update or delete on task_stop_cuts
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_stop_cuts_truncate_fence before truncate on task_stop_cuts
    for each statement execute function legion_tree_fence();
create trigger task_stop_cut_scopes_tree_fence after insert or update or delete on task_stop_cut_scopes
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_stop_cut_scopes_truncate_fence before truncate on task_stop_cut_scopes
    for each statement execute function legion_tree_fence();
