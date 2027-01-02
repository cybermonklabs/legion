set local lock_timeout = '3s';
lock table public.merge_window_repositories, public.repository_default_branches,
  public.workflow_task_readiness_base_tips in share row exclusive mode nowait;

insert into public.repository_default_branches as held (repo, default_branch, read_at)
select repo, default_branch, read_at from public.merge_window_repositories
on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at
where held.read_at < excluded.read_at;

insert into public.workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at, pushed_sha, pushed_at)
select repo, default_branch, base_sha, greatest(read_at, base_moved_at),
  case when base_moved_at is null then base_sha else '' end, coalesce(base_moved_at, read_at)
from public.merge_window_repositories where base_sha <> ''
on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at,
  pushed_sha = excluded.pushed_sha, pushed_at = excluded.pushed_at
where held.observed_at < excluded.observed_at;

update public.workflow_task_readiness_base_tips t set pushed_sha = null, pushed_at = w.base_moved_at
from public.merge_window_repositories w
where w.repo = t.repo and w.default_branch = t.base_ref and (t.pushed_at is null or t.pushed_at < w.base_moved_at);

do $$
begin
  if exists (
    select from public.merge_window_repositories w
    left join public.repository_default_branches b using (repo)
    left join public.workflow_task_readiness_base_tips t on t.repo = w.repo and t.base_ref = w.default_branch
    where b.repo is null or b.read_at < w.read_at or b.read_at = w.read_at and b.default_branch <> w.default_branch
      or w.base_sha <> '' and (t.repo is null or public.workflow_task_readiness_base_tip(w.default_branch, t.sha, t.observed_at,
        w.default_branch, w.base_sha, greatest(w.read_at, w.base_moved_at)) is distinct from t.sha)
  ) then
    raise exception 'a default branch or its newest commit differs between its two places';
  end if;
end
$$;

create function public.repository_base_from_window() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
declare
  moved timestamptz := case when new.base_moved_at is distinct from old.base_moved_at then new.base_moved_at end;
  seen timestamptz := greatest(new.read_at, new.base_moved_at);
begin
  if tg_op = 'INSERT' then
    insert into repository_default_branches (repo, default_branch, read_at)
    values (new.repo, new.default_branch, new.read_at) on conflict (repo) do nothing;
  end if;
  insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at, pushed_sha, pushed_at)
  select new.repo, new.default_branch, new.base_sha, seen, case when moved is not null then '' when tg_op = 'INSERT' then new.base_sha end, coalesce(moved, seen)
  where new.base_sha <> ''
  on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = greatest(held.observed_at, excluded.observed_at),
    pushed_sha = case when moved is not null or (excluded.sha in (held.sha, held.pushed_sha)) is not true then excluded.pushed_sha
      when held.pushed_at > excluded.observed_at - interval '1 minute' then held.pushed_sha end,
    pushed_at = case when moved is not null or (excluded.sha in (held.sha, held.pushed_sha)) is not true then excluded.pushed_at
      else greatest(held.pushed_at, excluded.observed_at - interval '1 minute') end
  where moved is not null and held.sha = old.base_sha and old.base_sha <> new.base_sha
    or moved is null and held.observed_at < excluded.observed_at
      and (tg_op = 'INSERT' or (new.default_branch, new.base_sha) <> (old.default_branch, old.base_sha)
        or new.base_moved_at is null or new.base_moved_at <= new.read_at - interval '1 minute')
      and (held.pushed_at is null or held.pushed_sha = excluded.sha or held.pushed_at <= excluded.observed_at - interval '1 minute');
  return null;
end
$$;
revoke execute on function public.repository_base_from_window() from public;

create trigger repository_base_from_window after insert or update of default_branch, base_sha
  on public.merge_window_repositories for each row execute function public.repository_base_from_window();

create or replace function public.owe_workflow_task_readiness(p_repo text, p_number integer, p_base text) returns void
language sql as $fn$
    with running as materialized (
        select holder.issue_key from (
            select distinct issue_key from workflow_task_slots where p_number = 0
        ) holder
        cross join lateral (
            select from issues where key = holder.issue_key and closed_at is null
            offset 0
        ) still_open
    ), owned as materialized (
        select p_number as number where p_number <> 0
        union
        select linked.number from running
        cross join lateral (
            select repo, number from workflow_task_pull_requests where issue_key = running.issue_key
            offset 0
        ) linked
        where linked.repo = p_repo
        union
        select named.number from running
        cross join lateral (
            select repo, number from pull_request_heads where issue_key = running.issue_key
            offset 0
        ) named
        where lower(named.repo) = p_repo
    ), owed as (
        insert into workflow_task_github_readiness_owed as held (issue_key, repository, number, head, basis, pending)
        select i.key, w.repo, w.number, h.head_sha, jsonb_build_array(
            w.github_readiness->>'base_ref', w.github_readiness->>'base', w.github_readiness->>'review',
            w.github_readiness->>'conflict', w.github_readiness->>'non_candidate', w.github_readiness->'head_approvals',
            w.github_readiness->'all_approvals_current',
            w.github_readiness->'open_review_requests',
            workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref),
            w.github_readiness->'head_checks', w.github_readiness#>'{rules,reviews}', w.github_readiness#>'{rules,required}',
            w.github_readiness#>'{rules,checks}', w.github_readiness#>'{rules,ref}', w.github_readiness#>'{rules,policy_at}',
            tip.sha,
            (select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = w.repo)), true
        from owned
        cross join lateral (
            select * from pull_request_window_facts facts
            where facts.repo = p_repo and facts.number = owned.number
            offset 0
        ) w
        join workflow_task_readiness_repositories watched on watched.repo = w.repo
        cross join lateral (
            select head_sha, base_ref, issue_key, attribution_complete from pull_request_heads
            where lower(repo) = w.repo and number = w.number
            order by event_at desc nulls last, checked_at desc nulls last, repo collate "C" limit 1
        ) h
        left join workflow_task_readiness_base_tips tip on tip.repo = w.repo and tip.base_ref = h.base_ref
        left join workflow_task_pull_requests b on b.repo = w.repo and b.number = w.number
        cross join lateral (
            select coalesce(b.issue_key, case when h.attribution_complete then h.issue_key end) as key
            offset 0
        ) owner
        cross join lateral (
            select key from issues
            where key = owner.key
              and closed_at is null and exists (select from workflow_task_slots s where s.issue_key = issues.key offset 0)
            offset 0
        ) i
        where (p_base = '' or h.base_ref = p_base or w.github_readiness#>>'{rules,ref}' = p_base)
          and coalesce(w.github_readiness->>'head', h.head_sha) = h.head_sha
        order by w.repo, w.number, i.key
        on conflict (issue_key, repository, number) do update
        set head = excluded.head, basis = excluded.basis, pending = true
        where (held.head, held.basis) is distinct from (excluded.head, excluded.basis)
        returning issue_key
    )
    select check_states_owe(issue_key) from owed;
$fn$;

create function public.repository_base_changed() returns trigger
  language plpgsql security definer set search_path to 'pg_catalog', 'public', 'pg_temp'
as $$
declare
  branches text[];
begin
  if tg_table_name = 'merge_window_repositories' then
    branches := array[new.followed_branch];
    if tg_op = 'UPDATE' then
      branches := branches || old.followed_branch;
    end if;
  elsif tg_table_name = 'repository_default_branches' then
    branches := array[new.default_branch];
    if tg_op = 'UPDATE' then
      if new.default_branch = old.default_branch then return null; end if;
      branches := branches || old.default_branch;
    end if;
  else
    if tg_op = 'UPDATE' and new.sha is not distinct from old.sha
       or not exists (select from repository_default_branches where repo = new.repo and default_branch = new.base_ref) then
      return null;
    end if;
    branches := array[new.base_ref];
  end if;
  if not exists (select from merge_window_repositories where repo = new.repo) then
    return null;
  end if;
  perform check_states_owe(owed.issue_key)
  from (
    select distinct h.issue_key
    from pull_request_heads h
    where lower(h.repo) = new.repo and h.state = 'open' and h.attribution_complete and h.base_ref = any(branches)
      and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key)
  ) owed;
  perform pg_notify('dispatch_merge_window', '');
  return null;
end
$$;
revoke execute on function public.repository_base_changed() from public;

create trigger check_states_owe_merge_basis after insert or update of default_branch
  on public.repository_default_branches for each row execute function public.repository_base_changed();
create trigger check_states_owe_merge_basis after insert or update of sha
  on public.workflow_task_readiness_base_tips for each row execute function public.repository_base_changed();

create function public.owe_workflow_task_readiness_base() returns trigger
  language plpgsql
as $$
begin
  if tg_table_name = 'repository_default_branches' then
    if tg_op = 'UPDATE' then
      if new.default_branch = old.default_branch then return null; end if;
      insert into workflow_task_readiness_base_tips as held (repo, base_ref, observed_at) values (new.repo, old.default_branch, 'epoch')
      on conflict (repo, base_ref) do update set observed_at = held.observed_at;
    end if;
    perform owe_workflow_task_readiness(new.repo, 0, case when tg_op = 'INSERT' then new.default_branch else '' end);
  elsif (tg_op = 'INSERT' or new.sha is distinct from old.sha)
      and exists (select from repository_default_branches where repo = new.repo and default_branch = new.base_ref) then
    perform owe_workflow_task_readiness(new.repo, 0, new.base_ref);
  end if;
  return null;
end
$$;

revoke execute on function public.owe_workflow_task_readiness_base() from public;

create constraint trigger owe_workflow_task_readiness_trunk after insert or update of default_branch
  on public.repository_default_branches deferrable initially deferred
  for each row execute function public.owe_workflow_task_readiness_base();
create constraint trigger owe_workflow_task_readiness_trunk after insert or update of sha
  on public.workflow_task_readiness_base_tips deferrable initially deferred
  for each row execute function public.owe_workflow_task_readiness_base();

create or replace function public.delivery_rank_queue_inputs() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
declare
  seeds text[];
begin
  if not issue_planned_blocker_delivery_enabled() then
    return null;
  end if;
  if tg_table_name in ('merge_window_repositories', 'repository_default_branches') then
    if (old.repo, old.default_branch) is not distinct from (new.repo, new.default_branch) then
      return null;
    end if;
    select array_agg(distinct h.issue_key) into seeds from pull_request_heads h
      where lower(h.repo) in (old.repo, new.repo) and h.state = 'merged' and h.issue_key is not null;
  elsif tg_table_name = 'events' then
    seeds := array[new.issue_key];
  else
    if tg_table_name = 'workflow_task_slots' then
      if (old.issue_key, old.task_key, old.task_id, old.merges, old.cancelled, old.attempt, old.result_attempt)
         is not distinct from
         (new.issue_key, new.task_key, new.task_id, new.merges, new.cancelled, new.attempt, new.result_attempt) then
        return null;
      end if;
    elsif tg_table_name = 'pull_request_heads' then
      if (old.issue_key, old.repo, old.number, old.head_sha, old.state, old.base_ref, old.merge_commit_sha, old.attribution_complete)
         is not distinct from
         (new.issue_key, new.repo, new.number, new.head_sha, new.state, new.base_ref, new.merge_commit_sha, new.attribution_complete) then
        return null;
      end if;
    elsif tg_table_name = 'workflow_task_pull_requests' then
      if (old.issue_key, old.task_key, old.repo, old.number) is not distinct from (new.issue_key, new.task_key, new.repo, new.number) then
        return null;
      end if;
    end if;
    seeds := array[old.issue_key, new.issue_key];
  end if;
  if exists (select from issue_links where kind = 'blocked_by' and target_key = any(seeds)) then
    insert into delivery_rank_order_wakes (project_key)
      select delivery_rank_order_projects(seeds) on conflict do nothing;
  end if;
  return null;
end $$;

create trigger delivery_rank_base_inputs after insert or delete or update of repo, default_branch
  on public.repository_default_branches for each row execute function public.delivery_rank_queue_inputs();
