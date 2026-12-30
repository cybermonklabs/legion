-- going_request_sources names each item a short answer's run gives its model: every search hit,
-- by kind and id, written before the model's first call (api.recordGoingSources), so before any
-- frame the item can shape. Each read of the run's stream checks that its reader can still read
-- every one, and withdraws the answer otherwise (api.canReplayShortCard): the answer's words can
-- name an item before, or without, a citation of it.
--
-- The table is new, so its key needs no concurrent build. Its foreign key takes SHARE ROW
-- EXCLUSIVE on going_requests for this transaction, which holds back a question's POST and the
-- sweep's delete of old runs and no read and no frame's write. The release before this one neither
-- reads nor writes the table, so the two roll side by side: a run the old build answers has no row
-- here, and its stream checks its citations and posts, as before. Rolling back past this migration
-- is an image rollback alone; the table left behind is read by nothing.
create table going_request_sources (
    request_id uuid not null references going_requests(id) on delete cascade,
    kind text not null,
    item_id text not null,
    primary key (request_id, kind, item_id)
);
