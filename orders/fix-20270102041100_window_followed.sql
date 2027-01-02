set local lock_timeout = '3s';
lock table public.merge_window_repositories in access exclusive mode;

alter table public.merge_window_repositories add column followed_branch text, add column followed_commit text;
update public.merge_window_repositories set followed_branch = default_branch, followed_commit = base_sha;
-- The table has one row for each repository of the merge window, and the statement above filled both columns.
-- squawk-ignore adding-not-nullable-field
alter table public.merge_window_repositories alter column followed_branch set not null, alter column followed_commit set not null;

create function public.merge_window_followed_pair() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    new.followed_branch := coalesce(new.followed_branch, new.default_branch);
    new.followed_commit := coalesce(new.followed_commit, new.base_sha);
  elsif (new.followed_branch, new.followed_commit) is not distinct from (old.followed_branch, old.followed_commit) then
    new.followed_branch := new.default_branch;
    new.followed_commit := new.base_sha;
  end if;
  new.default_branch := new.followed_branch;
  new.base_sha := new.followed_commit;
  return new;
end
$$;

revoke execute on function public.merge_window_followed_pair() from public;

create trigger merge_window_followed_pair before insert or update of followed_branch, followed_commit, default_branch, base_sha
  on public.merge_window_repositories for each row execute function public.merge_window_followed_pair();

create trigger check_states_owe_window_row after insert on public.merge_window_repositories
  for each row execute function public.repository_base_changed();
create trigger check_states_owe_older_gates after update on public.merge_window_repositories
  for each row when ((old.default_branch, old.base_sha) is distinct from (new.default_branch, new.base_sha))
  execute function public.repository_base_changed();

drop trigger check_states_owe_merge_basis on public.merge_window_repositories;
drop trigger owe_workflow_task_readiness_trunk on public.merge_window_repositories;
drop trigger delivery_rank_base_inputs on public.merge_window_repositories;
-- Only the triggers above called these two functions.
-- squawk-ignore ban-drop-function
drop function public.check_states_owe_merge_basis();
-- squawk-ignore ban-drop-function
drop function public.owe_workflow_task_readiness_trunk();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (followed_branch, followed_commit) on public.merge_window_repositories to dispatch_reader;
  end if;
end
$$;
