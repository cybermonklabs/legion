-- An automatic stale-plugin refresh that the replacement hold defers is a wait, and the daemon tells
-- the owner of the held role once that wait has stood past worker_background_hours. One row here
-- keeps the wait of one launch: claim_token and generation name the launch, held_since is the
-- daemon's clock at the first deferral of that launch's refresh, and told_at is the daemon's clock
-- when it queued that launch's refresh-held notice, null before. The start never moves once
-- written (store.StartStaleRefreshHold), so a turn, a change of the hold's class and a restart of
-- the daemon keep counting from it, and a relaunch, a new generation, starts a row of its own.
-- told_at is written in the transaction that queues the notice, so neither a restart nor a second
-- sweep tells the owner twice. Nothing deletes a row: a launch that ended is not read again.
--
-- A release that does not read this table leaves its rows unchanged, but it decodes neither a
-- refresh-held nor a refresh-held-alert notice, so each such row still queued fails there on
-- every attempt. To roll back, with every daemon on that database stopped, run this transaction.
-- It costs each telling still queued, which nobody then reads, and each hold's start, so a release
-- that tells again counts each hold from its next deferral and tells each launch once more.
--
-- begin;
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' in ('refresh-held', 'refresh-held-alert');
-- drop table if exists stale_refresh_holds;
-- delete from schema_version where version = 20261222192846;
-- commit;
create table stale_refresh_holds (
  claim_token text not null,
  generation bigint not null,
  held_since timestamptz not null,
  told_at timestamptz,
  primary key (claim_token, generation)
);

-- A hold is state of its claim's tree, so the write fence (20261222035058_tree_fence) holds the
-- table by its claim, as it holds claim_capabilities.
drop trigger if exists stale_refresh_holds_tree_fence on stale_refresh_holds;
create trigger stale_refresh_holds_tree_fence after insert or update or delete on stale_refresh_holds
    for each row execute function legion_tree_fence('claim', 'claim_token');
drop trigger if exists stale_refresh_holds_truncate_fence on stale_refresh_holds;
create trigger stale_refresh_holds_truncate_fence before truncate on stale_refresh_holds
    for each statement execute function legion_tree_fence();
