-- Retire queued number-only sibling closes and record default-ref movements. Keep plan removals.
--
-- Before a downgrade, let the current daemon finish every sibling close with a `closing_head`
-- checkpoint. If recovery cannot finish, check that pull request at GitHub. If it is closed at a
-- head not proved on the default branch, reopen it only when GitHub names Legion's implement App
-- as its current closer (`GET /repos/{owner}/{repo}/issues/{number}`, `closed_by.id` is that App's
-- bot user id): a person may have closed it after Legion's attempt. If GitHub names anyone else, or
-- no one, leave it closed and ask the issue's architect to decide before you clear the attempt.
-- Stop every daemon sharing the database before running this rollback. It refuses to discard
-- any `closing_head` checkpoint. It deletes rows with `sibling_heads` or `sibling_done`, which
-- the old daemon cannot decode, and their new notice kind. Sibling rows never hold legacy
-- `numbers`. The rollback cannot restore blind rows.
-- The old daemon does not hold an issue for a task pull request that a close Legion could not
-- confirm left open, or that a close GitHub does not name as Legion's left closed. Before rolling
-- back, settle each pull request this query names, open or closed:
-- select event_id from processed_events where source = 'unconfirmed-sibling-pr-close';
--
-- begin;
-- do $$ begin
--   if exists (select from outbox where kind = 'task_pull_requests_close' and payload ? 'closing_head') then
--     raise exception 'settle all in-flight sibling pull request closes before rolling back';
--   end if;
-- end $$;
-- delete from outbox where kind = 'task_pull_requests_close' and (payload ? 'sibling_heads' or payload ? 'sibling_done');
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'close-unmerged-task-head';
-- drop table close_default_refs;
-- delete from schema_version where version = 20261221111231;
-- commit;
delete from outbox
 where kind = 'task_pull_requests_close'
   and payload->>'comment' ~ '^Merged in #[0-9]+[.]$'
   and not (payload ? 'sibling_heads' or payload ? 'closing_head' or payload ? 'sibling_done');

-- Each default branch an ancestry read observed, with the count of its pushes the daemon has
-- processed since. A proof read at one count does not count after a push changes it.
create table close_default_refs (
  repo text not null,
  branch text not null,
  revision bigint not null check (revision > 0),
  primary key (repo, branch)
);
