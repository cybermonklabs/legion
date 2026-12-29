-- 20261223023410_worker_events_fence.up.sql — the write fence on the tables of tree state that the
-- worker events added.
--
-- worker_send_backs (20261222164728) holds rows of one issue, by its issue column, so it takes the
-- two triggers the tree fence (20261222035058) gives every table of issue rows: an after-row
-- trigger of class issue over that column, and a BEFORE TRUNCATE trigger.
-- issue_release_worker_sessions (20261222164726) holds the sessions a release of one issue
-- suspended, one row for each claim of the release's mark. It names no issue: its claim column
-- holds the claim's token, so it takes the after-row trigger of class claim over that column, as
-- claim_sessions does, and a BEFORE TRUNCATE trigger. The claim write that keeps a session
-- (store's putClaim, then queueClaimWorker) writes the claim's row first, so the row's tree is
-- the one the claim's own trigger judged in that transaction. state_published (20261222164729) is
-- one row for each project, the highest state sequence the outbox published, as
-- state_publication is, so it holds no tree's state and takes no trigger. No release before this
-- one writes either fenced table, so making the triggers waits for no writer.
--
-- The way back drops the four triggers and deletes this migration's version row; the release
-- before knows neither table. Run it before the way backs of the two tables' migrations and of
-- the tree fence, whose function the triggers call. It runs twice with no error.
--
-- begin;
-- drop trigger if exists worker_send_backs_tree_fence on worker_send_backs;
-- drop trigger if exists worker_send_backs_truncate_fence on worker_send_backs;
-- drop trigger if exists issue_release_worker_sessions_tree_fence on issue_release_worker_sessions;
-- drop trigger if exists issue_release_worker_sessions_truncate_fence on issue_release_worker_sessions;
-- delete from schema_version where version = 20261223023410;
-- commit;
create trigger worker_send_backs_tree_fence after insert or update or delete on worker_send_backs
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger worker_send_backs_truncate_fence before truncate on worker_send_backs
  for each statement execute function legion_tree_fence();
create trigger issue_release_worker_sessions_tree_fence after insert or update or delete on issue_release_worker_sessions
  for each row execute function legion_tree_fence('claim', 'claim');
create trigger issue_release_worker_sessions_truncate_fence before truncate on issue_release_worker_sessions
  for each statement execute function legion_tree_fence();
