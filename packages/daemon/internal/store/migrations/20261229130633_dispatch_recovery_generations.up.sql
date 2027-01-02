-- Repository recovery stages a listing in bounded transactions. Only a published
-- generation contributes to mirror reads. Live events still write the base tables,
-- so each visible value keeps its own Dispatch sequence fence. Folding a published
-- row into the base and removing it from the generation happen in one transaction.
--
-- A native admission read clears the blockers of the issue it owns and leaves
-- blockers_seq at zero, so that any later reading fills them again. Zero names no
-- reading, so a staged row older than that clear would win both the mirror read and
-- the fold. blockers_cleared_seq keeps the sequence of the clear for those two
-- comparisons alone, and the fill of a live reading reads blockers_seq as before.
--
-- Before pinning a release that reads only the base tables, stop every daemon of the
-- database, finish folding each published generation, discard unpublished work, and
-- drop what this migration made, so that the schema is the release before's again.
-- The way back is one DO statement, so it commits or fails whole: psql runs it as one statement
-- under ON_ERROR_STOP, and a caller that runs it inside a transaction of its own keeps that
-- transaction, which a BEGIN and COMMIT in the block would end. A failure at any line of it, the
-- last included, leaves the schema and this migration's row in schema_version as they were. Its
-- last statement takes that row out, so that the next upgrade runs this file again instead of
-- skipping it over a schema the way back dropped.
--
-- do $way_back$
-- begin
--   if to_regclass('public.dispatch_recovery_generations') is not null then
--     perform public.fold_dispatch_recovery(id, 2147483647) from public.dispatch_recovery_generations where state = 'published';
--   end if;
--   drop function if exists public.dispatch_mirror_rows(text[]);
--   drop function if exists public.fold_dispatch_recovery(bigint, integer);
--   drop view if exists public.published_dispatch_recovery_rows;
--   drop table if exists public.dispatch_recovery_rows;
--   drop table if exists public.dispatch_recovery_generations;
--   alter table if exists dispatch_issues drop column if exists blockers_cleared_seq;
--   delete from schema_version where version = 20261229130633;
-- end
-- $way_back$;
alter table dispatch_issues add column blockers_cleared_seq bigint not null default 0 check (blockers_cleared_seq >= 0);

create table dispatch_recovery_generations (
    id bigint generated always as identity primary key,
    project text not null,
    listing text not null,
    state text not null check (state in ('preparing', 'published', 'discarded'))
);

create unique index dispatch_recovery_current on dispatch_recovery_generations (project, state)
    where state in ('preparing', 'published');

create table dispatch_recovery_rows (
    generation bigint not null references dispatch_recovery_generations (id) on delete cascade,
    key text not null,
    seq bigint not null check (seq > 0),
    status text not null,
    cancelled_close_seq bigint not null default 0,
    parent text,
    blockers text[] not null,
    labels text[] not null,
    rank text not null,
    claimed_by text not null,
    claim_seq bigint not null check (claim_seq >= 0),
    primary key (generation, key)
);

create index dispatch_recovery_rows_key on dispatch_recovery_rows (key, generation);
create index dispatch_recovery_rows_parent on dispatch_recovery_rows (parent, generation, key);

create trigger dispatch_recovery_generations_tree_fence after insert or update or delete on dispatch_recovery_generations
    for each row execute function legion_tree_fence('exclusive');
create trigger dispatch_recovery_generations_truncate_fence before truncate on dispatch_recovery_generations
    for each statement execute function legion_tree_fence();
create trigger dispatch_recovery_rows_tree_fence after insert or update or delete on dispatch_recovery_rows
    for each row execute function legion_tree_fence('exclusive');
create trigger dispatch_recovery_rows_truncate_fence before truncate on dispatch_recovery_rows
    for each statement execute function legion_tree_fence();

create view published_dispatch_recovery_rows as
    select r.*, g.project
    from dispatch_recovery_rows r join dispatch_recovery_generations g on g.id = r.generation
    where g.state in ('preparing', 'published');

create function dispatch_mirror_rows(issue_keys text[])
returns table (key text, project text, status text, blockers text[], dispatch_seq bigint,
    claimed_by text, claim_seq bigint, parent text, labels text[], rank text, cancelled_close_seq bigint)
language sql stable as $$
    select k.key,
        case when s.seq > coalesce(least(b.status_seq, b.parent_seq, b.blockers_seq, b.labels_seq, b.rank_seq), 0)
            then s.project else b.project end,
        case when s.seq > coalesce(b.status_seq, 0) then s.status else b.status end,
        case when s.seq > coalesce(greatest(b.blockers_seq, b.blockers_cleared_seq), 0) then s.blockers else b.blockers end,
        greatest(b.dispatch_seq, s.seq),
        case when s.claim_seq > coalesce(c.claim_seq, 0) then s.claimed_by else coalesce(c.claimed_by, '') end,
        greatest(coalesce(c.claim_seq, 0), coalesce(s.claim_seq, 0)),
        case when s.seq > coalesce(b.parent_seq, 0) then s.parent else b.parent end,
        case when s.seq > coalesce(b.labels_seq, 0) then s.labels else b.labels end,
        case when s.seq > coalesce(b.rank_seq, 0) then s.rank else b.rank end,
        case when s.seq > coalesce(b.status_seq, 0) then s.cancelled_close_seq else b.cancelled_close_seq end
    from (select distinct unnest(issue_keys) as key) k
    left join dispatch_issues b on b.key = k.key
    left join dispatch_claims c on c.key = k.key
    left join published_dispatch_recovery_rows s on s.key = k.key
    where b.key is not null or s.key is not null or c.key is not null;
$$;

create function fold_dispatch_recovery(recovery_id bigint, batch_size integer) returns bigint
language sql volatile as $$
    with batch as (
        select key from dispatch_recovery_rows where generation = recovery_id order by key limit batch_size
    ), moved as (
        delete from dispatch_recovery_rows r using batch b, dispatch_recovery_generations g
        where r.generation = recovery_id and r.key = b.key and g.id = r.generation and g.state = 'published'
        returning r.*, g.project
    ), issues as (
        insert into dispatch_issues as held (key, project, dispatch_seq,
            status, status_seq, cancelled_close_seq, parent, parent_seq, blockers, blockers_seq, labels, labels_seq, rank, rank_seq)
        select key, project, seq, status, seq, cancelled_close_seq, parent, seq, blockers, seq, labels, seq, rank, seq from moved
        on conflict (key) do update set project = excluded.project,
            dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
            status = case when excluded.status_seq > held.status_seq then excluded.status else held.status end,
            cancelled_close_seq = case when excluded.status_seq > held.status_seq then excluded.cancelled_close_seq else held.cancelled_close_seq end,
            status_seq = greatest(held.status_seq, excluded.status_seq),
            parent = case when excluded.parent_seq > held.parent_seq then excluded.parent else held.parent end,
            parent_seq = greatest(held.parent_seq, excluded.parent_seq),
            blockers = case when excluded.blockers_seq > greatest(held.blockers_seq, held.blockers_cleared_seq)
                then excluded.blockers else held.blockers end,
            blockers_seq = case when excluded.blockers_seq > greatest(held.blockers_seq, held.blockers_cleared_seq)
                then excluded.blockers_seq else held.blockers_seq end,
            labels = case when excluded.labels_seq > held.labels_seq then excluded.labels else held.labels end,
            labels_seq = greatest(held.labels_seq, excluded.labels_seq),
            rank = case when excluded.rank_seq > held.rank_seq then excluded.rank else held.rank end,
            rank_seq = greatest(held.rank_seq, excluded.rank_seq)
        where least(held.status_seq, held.parent_seq, held.blockers_seq, held.labels_seq, held.rank_seq) < excluded.dispatch_seq
    ), claims as (
        insert into dispatch_claims as held (key, claimed_by, claim_seq)
        select key, claimed_by, claim_seq from moved where claim_seq > 0
        on conflict (key) do update set claimed_by = excluded.claimed_by, claim_seq = excluded.claim_seq
        where held.claim_seq < excluded.claim_seq
    )
    select count(*) from moved;
$$;
