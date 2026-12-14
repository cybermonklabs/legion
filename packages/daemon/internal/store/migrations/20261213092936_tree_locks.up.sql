-- 20261213092936_tree_locks.up.sql — every project whose tree a transaction resolves takes part in
-- its barrier, an unrecorded issue has a key of its own, and the fence holds an exclusive
-- operation to the projects whose barriers it holds and a resting step's write to its ancestors'
-- keys (INFRA-9065 spec v20 R2).
--
-- Tree keys are one namespace for every project of a database, but each project has its own
-- barrier. A step of one project can rest on an issue of another (record's RestingRoots), so a
-- fact of BET can resolve a tree of INFRA, and without a rule across projects a shared fact of BET
-- and an exclusive operation of INFRA would hold no lock in common. So:
--
--   - legion_take_trees takes, in shared mode, the barrier of its own project and of every
--     project that owns a tree it resolves or an issue key it names, and of every project the
--     caller names (p_projects: the projects an earlier attempt of the same write resolved). It
--     takes them all in ascending order of their lock keys, before any key, as it takes the keys
--     in ascending order of theirs. It resolves the scope once before the barriers, to know their
--     projects, and once after the keys; a scope that moved between the two raises LGT02, as one
--     that moved while its keys were taken does.
--   - legion_take_exclusive takes, in exclusive mode, the barrier of its own project and of each
--     project the caller names, in the same order, then legion.apply_fact. Its fence is
--     `exclusive:<the projects whose barriers it holds>`.
--   - A tree's project is its root's key before its first `-`, the Dispatch project key that
--     names the project's daemon (claim.ProjectOfKey), upper-cased (legion_tree_project). A
--     project's barrier is keyed by its upper-cased name, as a daemon's project and an issue's
--     key name one project whatever their case (claim.KeyOfProject); every project's name in
--     use is upper case, so the key of each is the key 20261212082621 took.
--   - An issue key, `issue/<key>` in the namespace of the tree keys, is the key of an issue that
--     is not recorded: a fact that reads the steps resting on an unrecorded ancestor, or applies an
--     unrecorded issue's update, holds it, and every writer of a step resting on that ancestor
--     holds it too.
--
-- legion_tree_fence then refuses, besides what 20261212140121_tree_fence refuses:
--
--   - under an exclusive fence, a write of a row of a tree whose project's barrier the operation
--     does not hold, or of a row of an issue that no row records whose key names such a project
--     (a shared fact of that project writes it under the issue's key): SQLSTATE LGT04, with that
--     project as the error's detail, and treelock.Next runs the operation again holding that
--     barrier too;
--   - a write of a design_gates row that changes what the step rests on (rests_on, basis_issue,
--     basis_pending_ask or basis_artifact_id), unless the transaction holds each ancestor's key,
--     old and new: the ancestor's tree key, or its issue key where it is not recorded (LGT01), or
--     under an exclusive fence the barrier of each ancestor's project (LGT04).
--
-- A row of an unrecorded issue, whose tree the fence finds none of, passes where the transaction
-- holds that issue's key.
--
-- The insert of a controller notice of the project's own of a kill of one of the controller's
-- programs (outbox kind controller_notice, its issue the key of the transaction's own project,
-- which legion_take_trees names in its fence as `project:<P>`, its payload's kind
-- memory-guard-kill) is a row of no tree that every transaction may write, as a state kind's row
-- is: its one writer (workflow's controllerMemoryGuardKill) inserts one for each kill and never
-- folds it into another, and the one read that folds controller notices (record's
-- ControllerNoticePending) is a project read, which runs under the exclusive barrier alone. An
-- update or delete of that row, and any other controller notice of the project, is refused under a
-- shared scope as before (INFRA-6726's architect,
-- dispatch://INFRA-9065/comment/7942f69a-04c3-4723-ae43-64c0efc56337).
--
-- listener_reports leaves the fence (record's open class): its row is the project's last ready
-- report of the Envoy listener, which its one reader (store's ListenerReadyAt) reads in a
-- transaction of its own that takes no barrier, and which each write keeps by its greatest()
-- upsert whatever the order of two reports. So a listener's ready report, which writes that row
-- alone, runs with no tree (intake.ScopeOf) instead of exclusive.
--
-- legion_take_exclusive(text), C1's take, which every write of a daemon of the release before
-- calls (C1's and C2's daemons hold the barrier exclusive for each write), stays while that release
-- can still run beside this one on a database the daemons of several projects share. It now takes,
-- in exclusive mode, the barrier of its own project and of every project that owns a recorded
-- tree, in ascending order of their lock keys as every other take does, then legion.apply_fact, and
-- sets no fence, as before. Such a write may write a row of any project's tree and cannot run
-- again on LGT04, so it holds every project's barrier: it excludes every shared fact of this
-- release, of any project, and every exclusive operation, as it did when each write took
-- legion.apply_fact. A later migration drops it once no daemon of the release before can run.
--
-- Dropping and creating a function reads no row of any table. The way back recreates
-- 20261212173549_tree_scope_heads's legion_take_trees, C1's legion_take_exclusive and
-- 20261212140121_tree_fence's legion_tree_fence, whose triggers keep calling it. Stop the daemons
-- before it.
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
-- create trigger listener_reports_tree_fence after insert or update or delete on listener_reports for each row execute function legion_tree_fence('exclusive');
-- delete from schema_version where version = 20261213092936;
-- commit;
drop function legion_take_trees(text, text[], text[], text[], text[], int[], text[], text[], text[]);

create function legion_tree_project(p_root text) returns text language sql immutable as $$
  select upper(split_part(p_root, '-', 1))
$$;

-- The take of the release before's daemons (the header): every project's barrier, then
-- legion.apply_fact, with no fence.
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
    if projects is not null then
      -- A row of no tree (the controller's claim, its tree '', and what opens or binds it) is of no
      -- project's tree: the exclusive operation's own project barrier covers it. A row of an issue
      -- that no row records is of the project its key names, whose shared facts hold that issue's
      -- key (issue/<key>) to write it.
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
    if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
        and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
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

-- A production check's tree column names the tree its issue was in when the check opened, and a
-- move leaves it stale, so the fence reads the row's issue instead (record's FenceClasses).
drop trigger production_checks_tree_fence on production_checks;
create trigger production_checks_tree_fence after insert or update or delete on production_checks for each row execute function legion_tree_fence('issue', 'issue');

-- listener_reports keeps itself by its greatest() upsert and is read with no barrier (the header).
drop trigger listener_reports_tree_fence on listener_reports;
