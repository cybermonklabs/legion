create table admission_slot_reservations (
    id uuid not null default gen_random_uuid() unique,
    issue text primary key references issues (key) on delete cascade,
    tree text not null,
    generation bigint not null,
    local_revision bigint not null,
    status text not null,
    phase text not null,
    dispatch_revision bigint not null,
    slot_index integer not null unique check (slot_index >= 0),
    reserved_at timestamptz not null
);

create trigger admission_slot_reservations_tree_fence
    after insert or update or delete on admission_slot_reservations
    for each row execute function legion_tree_fence('exclusive');
create trigger admission_slot_reservations_truncate_fence
    before truncate on admission_slot_reservations
    for each statement execute function legion_tree_fence();
