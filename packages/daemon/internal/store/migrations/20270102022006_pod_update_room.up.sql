-- A capacity hold and its withdrawn rounds belong to the pod, not the daemon process.
--
-- begin;
-- alter table claims drop column update_round_withdrawals, drop column update_round_epoch_opened_at;
-- drop table pod_update_room;
-- delete from schema_version where version = 20270102022006;
-- commit;
create table pod_update_room (
    project text not null,
    issue text not null,
    pod_uid text not null,
    began_at timestamptz not null,
    withdrawals integer not null default 0,
    requested boolean not null default false,
    expiry_seen boolean not null default false,
    primary key (project, issue, pod_uid)
);
create trigger pod_update_room_tree_fence after insert or update or delete on pod_update_room
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_update_room_truncate_fence before truncate on pod_update_room
    for each statement execute function legion_tree_fence();

alter table claims
    add column update_round_withdrawals integer not null default 0,
    add column update_round_epoch_opened_at timestamptz;
