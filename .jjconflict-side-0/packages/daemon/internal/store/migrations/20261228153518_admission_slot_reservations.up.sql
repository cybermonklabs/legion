-- 20261228153518_admission_slot_reservations.up.sql — capacity held while Dispatch checks admission.
--
-- Before running the way back, let the daemon settle all reservations and then stop every daemon
-- using the database. The earlier daemon cannot protect a pending reservation.
--
-- begin;
-- lock table admission_slot_reservations in access exclusive mode;
-- do $way_back$
-- begin
--     if exists (select 1 from admission_slot_reservations) then
--         raise exception 'admission slot reservations are still pending';
--     end if;
-- end $way_back$;
-- drop table admission_slot_reservations;
-- delete from schema_version where version = 20261228153518;
-- commit;
create table admission_slot_reservations (
    id uuid not null default gen_random_uuid() unique,
    issue text primary key references issues (key) on delete cascade,
    tree text not null,
    generation bigint not null,
    dispatch_revision bigint not null,
    move_to_active boolean not null default false,
    slot_index integer not null unique check (slot_index >= 0),
    reserved_at timestamptz not null
);

create trigger admission_slot_reservations_tree_fence
    after insert or update or delete on admission_slot_reservations
    for each row execute function legion_tree_fence('exclusive');
create trigger admission_slot_reservations_truncate_fence
    before truncate on admission_slot_reservations
    for each statement execute function legion_tree_fence();
