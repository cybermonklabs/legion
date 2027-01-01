-- packages/envoy/internal/cipher/store/migrations/0079_group_members.up.sql
-- The members of each group, as a sync last told the broker (PUT /v1/groups, groups.Directory):
-- the whole set at once, replaced in one transaction.
-- group_members_head is its one row: revision moves when the set's content changes and at no
-- other time, and as_of is when the sync read the set it last wrote, null before the first. A
-- write whose as_of is not newer than the stored one is refused and changes nothing, so no
-- revision describes an older read than the one before it.
-- group_member_lists is the set itself: a group with no row is one the broker was not told, which
-- is not the same as a group listed with no member.
create table group_members_head (
    id boolean primary key default true check (id),
    revision bigint not null default 0 check (revision >= 0),
    as_of timestamptz,
    written_at timestamptz,
    written_by text
);

insert into group_members_head (id) values (true);

create table group_member_lists (
    group_name text primary key check (group_name <> ''),
    members text[] not null
);
