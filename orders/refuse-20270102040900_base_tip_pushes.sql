set local lock_timeout = '3s';
alter table public.workflow_task_readiness_base_tips add column pushed_sha text, add column pushed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (pushed_sha, pushed_at) on public.workflow_task_readiness_base_tips to dispatch_reader;
  end if;
end
$$;

create function public.base_tip_of_older_build() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if new.pushed_at is null then
      new.pushed_sha := case when new.observed_at > statement_timestamp() then '' else new.sha end;
      new.pushed_at := new.observed_at;
    end if;
    return new;
  end if;
  if (new.pushed_sha, new.pushed_at) is distinct from (old.pushed_sha, old.pushed_at) then
    return new;
  end if;
  if new.sha is distinct from old.sha and new.observed_at > statement_timestamp() then
    new.pushed_sha := '';
    new.pushed_at := new.observed_at;
  elsif new.sha in (old.sha, old.pushed_sha) then
    if new.observed_at <= statement_timestamp() and old.pushed_at < new.observed_at - interval '1 minute' then
      new.pushed_sha := null;
      new.pushed_at := new.observed_at - interval '1 minute';
    end if;
  else
    if old.pushed_at > new.observed_at - interval '1 minute'
        and (exists (select from merge_window_repositories w where w.repo = new.repo)
          or exists (select from workflow_task_readiness_repositories watched where watched.repo = new.repo)) then
      return null;
    end if;
    new.pushed_sha := new.sha;
    new.pushed_at := new.observed_at;
  end if;
  return new;
end
$$;
revoke execute on function public.base_tip_of_older_build() from public;

create trigger base_tip_of_older_build before insert or update of sha
  on public.workflow_task_readiness_base_tips for each row execute function public.base_tip_of_older_build();
