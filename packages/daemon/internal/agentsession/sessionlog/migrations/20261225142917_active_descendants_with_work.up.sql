-- A descendant holds a slot of its root's tree while it has work (unfinished: a running turn,
-- open calls, or, while it is open, wake inputs, a compaction or a close waiting), not while it is
-- merely open, so an idle child frees its slot without ending.
drop index sessions_active_descendants;
create index sessions_active_descendants on sessions (root_id)
    where parent_id is not null and unfinished;
