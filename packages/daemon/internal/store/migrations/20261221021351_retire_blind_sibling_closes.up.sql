-- Retire queued number-only sibling pull request closes. Keep plan-removal closes. No schema changes.
--
-- Before a downgrade, let the current daemon finish every sibling close with a `closing_head`
-- checkpoint. If recovery cannot finish, check that pull request at GitHub. Reopen it if it is
-- closed at an unproved head before retiring the row. Stop every daemon sharing the database
-- before running this rollback. It refuses to discard any `closing_head` checkpoint. It deletes
-- rows with `sibling_heads` or `sibling_done`, which the old daemon cannot decode, and their new
-- notice kind. Sibling rows never hold legacy `numbers`. The rollback cannot restore blind rows.
--
-- begin;
-- do $$ begin
--   if exists (select from outbox where kind = 'task_pull_requests_close' and payload ? 'closing_head') then
--     raise exception 'settle all in-flight sibling pull request closes before rolling back';
--   end if;
-- end $$;
-- delete from outbox where kind = 'task_pull_requests_close' and (payload ? 'sibling_heads' or payload ? 'sibling_done');
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'close-unmerged-task-head';
-- delete from schema_version where version = 20261221021351;
-- commit;
delete from outbox
 where kind = 'task_pull_requests_close'
   and payload->>'comment' ~ '^Merged in #[0-9]+[.]$'
   and not (payload ? 'sibling_heads' or payload ? 'closing_head' or payload ? 'sibling_done');
