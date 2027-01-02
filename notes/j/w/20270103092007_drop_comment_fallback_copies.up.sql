-- The second copies of a comment to a session or a role. No release at or above the rollback floor writes or reads one: the
-- outbox delivers each comment. Nothing points to the table, and it points to nothing.
--
-- No .down.sql: a release at or above the rollback floor runs without the table.
set local lock_timeout = '500ms';
lock table public.comment_fallback_copies in access exclusive mode nowait;
-- legion-envoy-v@RELEASE@ stopped using comment_fallback_copies.
-- squawk-ignore ban-drop-table
drop table public.comment_fallback_copies;
drop function public.comment_fallback_copies_row_security_stamp();
