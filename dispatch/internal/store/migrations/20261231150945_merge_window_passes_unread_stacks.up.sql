-- 20261231150945_merge_window_passes_unread_stacks.up.sql
--
-- The time from which each pull request's stack has been unread at every judgement of the
-- repository: a JSON object of input, the input of the judgement that wrote it, and since, an
-- object from each pull request's number to that time. Once a stack has been unread for
-- mergewindow.GitHubReadBound, the merge window's evaluator holds by it only its own pull requests
-- and those that one of its outcomes holds, and its replicas take the passes in turn, so the times
-- are the repository's and not one process's. A judgement writes them in the statement that makes
-- its input the pending one, so they stand or fail with that judgement.
--
-- Additive: the release before names its columns of merge_window_passes and never reads this one,
-- and a nullable column with no default is a catalog change that rewrites no row. A judgement of
-- that release makes its own input the pending one and leaves this column as it was, so the next
-- judgement that reads the column finds another input there and starts each wait again; rollback
-- is the image alone. The catalog change holds merge_window_passes ACCESS EXCLUSIVE for its catalog
-- write.

alter table merge_window_passes add column unread_stacks jsonb;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (unread_stacks) on merge_window_passes to dispatch_reader;
  end if;
end
$$;
