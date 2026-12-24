-- Way back before this daemon starts reserving slots: the migration leaves legacy slots unchanged.
--
-- begin;
-- drop table if exists slot_reservations;
-- delete from schema_version where version = 20261224003649;
-- commit;

create table slot_reservations (
    issue text primary key,
    project text not null,
    reservation_id uuid not null unique,
    request_id uuid unique,
    run_epoch bigint not null check (run_epoch >= 0),
    route text not null check (route in ('grant', 'status_only')),
    state text not null check (state in ('pending', 'committed')),
    reserved_at timestamptz not null,
    slot_index integer not null check (slot_index >= 0),
    grant_revision bigint check (grant_revision >= 0),
    experiment_id text,
    experiment_group integer,
    unique (project, slot_index),
    check ((route = 'status_only' and request_id is null and state = 'committed' and grant_revision is null)
        or (route = 'grant' and request_id is not null and (state = 'committed') = (grant_revision is not null))),
    check ((experiment_id is null and experiment_group is null)
        or (experiment_id is not null and experiment_group is not null and experiment_group between 1 and 3))
);

insert into slot_reservations (issue, project, reservation_id, run_epoch, route, state, reserved_at, slot_index)
select s.issue, i.project, gen_random_uuid(), coalesce(e.run_epoch, 0), 'status_only', 'committed', s.admitted_at, s.index
from slots s join issues i on i.key = s.issue
left join engine_issues e on e.issue_key = s.issue and e.project = i.project
where coalesce(nullif(e.status, ''), i.status) in ('in_progress', 'testing', 'needs_review');

create trigger slot_reservations_tree_fence after insert or update or delete on slot_reservations
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger slot_reservations_truncate_fence before truncate on slot_reservations
    for each statement execute function legion_tree_fence();
