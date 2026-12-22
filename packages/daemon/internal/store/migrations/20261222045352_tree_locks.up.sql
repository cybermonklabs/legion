-- 20261222045352_tree_locks.up.sql — fence writes by the project barriers and keys they hold.
--
-- Shared writes take the barriers of their own project, the projects of the resolved trees and
-- unrecorded issue keys, and projects carried from an earlier attempt. Take distinct barrier lock
-- keys in ascending order before any tree or issue lock key. Re-resolve the trees afterward;
-- LGT02 means the scope changed while the locks were being taken. An unrecorded issue takes
-- issue/<key>, not tree/<root>. A tree's project is the upper-case prefix before its first '-'.
--
-- Exclusive writes take the named project barriers in the same order before legion.apply_fact.
-- They may write project-wide tables but need the barriers of any trees or unrecorded issue
-- keys they write. LGT04 names a missing project in its detail so the caller can retry. The
-- one-argument legion_take_exclusive bridge for older daemons takes all recorded tree projects
-- and its own project in that order, then legion.apply_fact, and still sets no fence.
--
-- Keep the trigger classes and validated delete cascades from 20261222035058_tree_fence, except
-- that production_checks follows the current issue tree and listener_reports has no trigger.
-- TRUNCATE requires an unfenced transaction: a project barrier cannot cover a whole table.
-- A change to a design gate's basis or resting issues needs the keys of its old and new ancestors
-- (or their project barriers in exclusive mode). A shared write may insert its own project's
-- memory-guard-kill controller notice; updates, deletes, and other notices have no such exception.
--
-- Stop the daemons before the way back. It restores the head-aware lock function, C1's exclusive
-- take, and C2's trigger function and arguments.
--
-- begin;
-- drop function if exists legion_take_trees(text, text[], text[], text[], text[], int[], text[], text[], text[], text[], text[]);
-- drop function if exists legion_take_exclusive(text, text[]);
-- drop function if exists legion_tree_project(text);
-- create function legion_take_trees(p_project text, p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[],
--     p_claims text[], p_head_repos text[], p_head_branches text[])
-- returns text[] language plpgsql as $$
-- declare
--   resolved text[];
--   again text[];
--   h int;
-- begin
--   perform pg_advisory_xact_lock_shared(1208004, hashtext(p_project));
--   resolved := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
--   for h in select distinct hashtext('tree/' || t) from unnest(resolved) t order by 1 loop
--     perform pg_advisory_xact_lock(1208003, h);
--   end loop;
--   again := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
--   if again is distinct from resolved then
--     raise exception using errcode = 'LGT02', message = format('legion tree scope moved from %s to %s while its keys were taken', resolved, again);
--   end if;
--   perform set_config('legion.fence', 'trees:' || array_to_string(resolved, ','), true);
--   return resolved;
-- end $$;
-- create or replace function legion_take_exclusive(p_project text) returns void language plpgsql as $$
-- begin
--   perform pg_advisory_xact_lock(1208004, hashtext(p_project));
--   perform pg_advisory_xact_lock(hashtext('legion.apply_fact'));
-- end $$;
-- create or replace function legion_tree_fence() returns trigger language plpgsql as $$
-- declare
--   fence text := current_setting('legion.fence', true);
--   held text[];
--   rec jsonb;
--   tree text;
-- begin
--   if fence is null or fence = '' then
--     return null;
--   end if;
--   if tg_op = 'TRUNCATE' then
--     raise exception using errcode = 'LGT01',
--       message = format('legion tree fence: TRUNCATE on %s requires the exclusive barrier', tg_table_name);
--   end if;
--   held := string_to_array(substr(fence, length('trees:') + 1), ',');
--   foreach rec in array case tg_op when 'INSERT' then array[to_jsonb(new)] when 'DELETE' then array[to_jsonb(old)]
--                               else array[to_jsonb(old), to_jsonb(new)] end loop
--     if tg_table_name = 'outbox' and rec->>'kind' in ('state_change', 'state_admission', 'state_boot') then
--       continue;
--     end if;
--     tree := case tg_argv[0]
--       when 'tree' then rec->>tg_argv[1]
--       when 'issue' then (select i.tree from issues i where i.key = rec->>tg_argv[1])
--       when 'claim' then (select c.tree from claims c where c.token = rec->>tg_argv[1])
--       when 'pull_request' then (select i.tree from pull_requests p join issues i on i.key = p.issue
--         where lower(p.repo) = lower(rec->>tg_argv[1]) and p.number = (rec->>tg_argv[2])::int)
--     end;
--     if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
--         and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
--       continue;
--     end if;
--     if tree is null or not (tree = any(held)) then
--       raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
--         tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
--     end if;
--   end loop;
--   return null;
-- end $$;
-- drop trigger production_checks_tree_fence on production_checks;
-- create trigger production_checks_tree_fence after insert or update or delete on production_checks for each row execute function legion_tree_fence('tree', 'tree');
-- do $listener_fence$
-- begin
--   if to_regclass('listener_reports') is not null
--       or not exists (select 1 from schema_version where version = 20261222043457) then
--     create trigger listener_reports_tree_fence after insert or update or delete on listener_reports
--       for each row execute function legion_tree_fence('exclusive');
--     create trigger listener_reports_truncate_fence before truncate on listener_reports
--       for each statement execute function legion_tree_fence();
--   end if;
-- end $listener_fence$;
-- delete from schema_version where version = 20261222045352;
-- commit;
drop function legion_take_trees(text, text[], text[], text[], text[], int[], text[], text[], text[]);

create function legion_tree_project(p_root text) returns text language sql immutable as $$
  select upper(split_part(p_root, '-', 1))
$$;

-- Older daemons take every recorded tree project's barrier, then legion.apply_fact, with no fence.
create or replace function legion_take_exclusive(p_project text) returns void language plpgsql as $$
declare
  h int;
begin
  for h in select distinct hashtext(p) from (select upper(p_project) as p
      union select legion_tree_project(tree) from issues where tree <> '') s order by 1 loop
    perform pg_advisory_xact_lock(1208004, h);
  end loop;
  perform pg_advisory_xact_lock(hashtext('legion.apply_fact'));
end $$;

create function legion_take_trees(p_project text, p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[],
    p_claims text[], p_head_repos text[], p_head_branches text[], p_issue_keys text[], p_projects text[], out roots text[], out projects text[])
language plpgsql as $$
declare
  again text[];
  h int;
begin
  roots := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
  select array_agg(p order by hashtext(p), p) into projects from (
    select upper(p_project) as p
    union select legion_tree_project(t) from unnest(roots) t
    union select legion_tree_project(k) from unnest(p_issue_keys) k
    union select upper(unnest(p_projects))) s
  where p <> '';
  for h in select distinct hashtext(p) from unnest(projects) p order by 1 loop
    perform pg_advisory_xact_lock_shared(1208004, h);
  end loop;
  for h in select distinct hashtext(k) from (select 'tree/' || t from unnest(roots) t union select 'issue/' || i from unnest(p_issue_keys) i) s(k) order by 1 loop
    perform pg_advisory_xact_lock(1208003, h);
  end loop;
  again := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
  if again is distinct from roots then
    raise exception using errcode = 'LGT02', message = format('legion tree scope moved from %s to %s while its barriers and keys were taken', roots, again);
  end if;
  perform set_config('legion.fence', 'trees:' || array_to_string(roots, ',') || ';issues:' || array_to_string(coalesce(p_issue_keys, '{}'), ',')
    || ';project:' || upper(p_project), true);
end $$;

create function legion_take_exclusive(p_project text, p_projects text[]) returns void language plpgsql as $$
declare
  projects text[];
  h int;
begin
  select array_agg(p order by hashtext(p), p) into projects from (select upper(p_project) as p union select upper(unnest(p_projects))) s;
  for h in select distinct hashtext(p) from unnest(projects) p order by 1 loop
    perform pg_advisory_xact_lock(1208004, h);
  end loop;
  perform pg_advisory_xact_lock(hashtext('legion.apply_fact'));
  perform set_config('legion.fence', 'exclusive:' || array_to_string(projects, ','), true);
end $$;

create or replace function legion_tree_fence() returns trigger language plpgsql as $$
declare
  fence text := current_setting('legion.fence', true);
  held text[] := '{}';
  keys text[] := '{}';
  projects text[];
  part text;
  own text;
  rec jsonb;
  tree text;
  project text;
  ancestors text[];
  ancestor text;
begin
  if fence is null or fence = '' then
    return null;
  end if;
  -- TRUNCATE is table-wide, even with an exclusive barrier for one project.
  if tg_op = 'TRUNCATE' then
    raise exception using errcode = 'LGT01',
      message = format('legion tree fence: cannot TRUNCATE %s under a scoped write fence', tg_table_name);
  end if;
  if starts_with(fence, 'exclusive:') then
    projects := string_to_array(substr(fence, length('exclusive:') + 1), ',');
  else
    foreach part in array string_to_array(fence, ';') loop
      if starts_with(part, 'trees:') then
        held := string_to_array(substr(part, length('trees:') + 1), ',');
      elsif starts_with(part, 'issues:') then
        keys := string_to_array(substr(part, length('issues:') + 1), ',');
      elsif starts_with(part, 'project:') then
        own := substr(part, length('project:') + 1);
      end if;
    end loop;
  end if;
  foreach rec in array case tg_op when 'INSERT' then array[to_jsonb(new)] when 'DELETE' then array[to_jsonb(old)]
                              else array[to_jsonb(old), to_jsonb(new)] end loop
    if tg_table_name = 'outbox' and rec->>'kind' in ('state_change', 'state_admission', 'state_boot') then
      continue;
    end if;
    if tg_op = 'INSERT' and tg_table_name = 'outbox' and rec->>'kind' = 'controller_notice'
        and upper(rec->>'issue') = own and rec->'payload'->>'kind' = 'memory-guard-kill' then
      continue;
    end if;
    tree := case tg_argv[0]
      when 'tree' then rec->>tg_argv[1]
      when 'issue' then (select i.tree from issues i where i.key = rec->>tg_argv[1])
      when 'claim' then (select c.tree from claims c where c.token = rec->>tg_argv[1])
      when 'pull_request' then (select i.tree from pull_requests p join issues i on i.key = p.issue
        where lower(p.repo) = lower(rec->>tg_argv[1]) and p.number = (rec->>tg_argv[2])::int)
    end;
    -- Let the deleted parent's trigger judge the tree, even if the issue moved to a tree
    -- whose project differs from its issue-key prefix. A direct orphan delete gets no pass.
    if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
        and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
      continue;
    end if;
    if projects is not null then
      -- Rows of the exclusive class and tree-less controller rows need the caller's barrier
      -- only. An unrecorded issue, however, can have a shared writer in the project it names.
      project := case
        when tree is not null and tree <> '' then legion_tree_project(tree)
        when tree is null and tg_argv[0] = 'issue' and strpos(rec->>tg_argv[1], '-') > 0 then legion_tree_project(rec->>tg_argv[1])
      end;
      if project is not null and not (project = any(projects)) then
        raise exception using errcode = 'LGT04', detail = project, message = format(
          'legion tree fence: %s on %s writes %s of project %s, whose barrier the exclusive operation does not hold (%s)',
          tg_op, tg_table_name, coalesce('tree ' || nullif(tree, ''), 'issue ' || (rec->>tg_argv[1])), project, fence);
      end if;
      continue;
    end if;
    if tree is null and tg_argv[0] = 'issue' and (rec->>tg_argv[1]) = any(keys) then
      continue;
    end if;
    if tree is null or not (tree = any(held)) then
      raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
        tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
    end if;
  end loop;
  -- Nested, so no other table's record is asked for design_gates' columns.
  if tg_table_name = 'design_gates' then
    if tg_op <> 'UPDATE' then
      ancestors := '{}';
    elsif old.rests_on is distinct from new.rests_on or old.basis_issue is distinct from new.basis_issue
        or old.basis_pending_ask is distinct from new.basis_pending_ask or old.basis_artifact_id is distinct from new.basis_artifact_id then
      ancestors := '{}';
    end if;
  end if;
  if ancestors is not null then
    if tg_op <> 'INSERT' then
      ancestors := ancestors || coalesce(old.rests_on, '{}') || coalesce(array[old.basis_issue], '{}');
    end if;
    if tg_op <> 'DELETE' then
      ancestors := ancestors || coalesce(new.rests_on, '{}') || coalesce(array[new.basis_issue], '{}');
    end if;
    foreach ancestor in array ancestors loop
      continue when ancestor is null or ancestor = '';
      tree := (select i.tree from issues i where i.key = ancestor);
      if projects is not null then
        project := legion_tree_project(coalesce(tree, ancestor));
        if not (project = any(projects)) then
          raise exception using errcode = 'LGT04', detail = project, message = format(
            'legion tree fence: %s on design_gates rests a step on %s of project %s, whose barrier the exclusive operation does not hold (%s)',
            tg_op, ancestor, project, fence);
        end if;
      elsif not (coalesce(tree = any(held), false) or (tree is null and ancestor = any(keys))) then
        raise exception using errcode = 'LGT01', message = format(
          'legion tree fence: %s on design_gates rests a step on %s, whose key the transaction does not hold (%s)', tg_op, ancestor, fence);
      end if;
    end loop;
  end if;
  return null;
end $$;

-- The recorded production check's tree column can be stale after its issue moves.
drop trigger production_checks_tree_fence on production_checks;
create trigger production_checks_tree_fence after insert or update or delete on production_checks for each row execute function legion_tree_fence('issue', 'issue');

-- The listener report is written and read without a barrier. Idle-release
-- removal may have already dropped it.
do $listener_fence$
begin
  if to_regclass('listener_reports') is not null
      or not exists (select 1 from schema_version where version = 20261222043457) then
    drop trigger listener_reports_tree_fence on listener_reports;
    drop trigger listener_reports_truncate_fence on listener_reports;
  end if;
end $listener_fence$;
