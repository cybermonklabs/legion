-- Record when a pull request last became due for a merge-state read. The daemon rejects
-- an older response without using this timestamp as the time GitHub answered. Existing
-- rows start at the zero time and keep their recorded answers and any pending base push.
--
-- It carries no way back: earlier releases name the pull request columns they read and
-- write, so they neither depend on this fence nor put an invalidation stamp on the wire.
alter table pull_requests add column merge_read_fence timestamptz not null default '0001-01-01 00:00:00+00';
