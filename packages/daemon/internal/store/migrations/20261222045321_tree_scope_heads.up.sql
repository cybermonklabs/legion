-- 20261222045321_tree_scope_heads.up.sql — a scope can name a pull request's head branch.
--
-- A head can have pull requests from several trees. legion_tree_scope and legion_take_trees
-- take parallel repository and head-branch arrays; each head resolves to all its pull requests'
-- trees. The lookup uses pull_requests_lower_repo_branch and compares repository names without
-- case. A head with no recorded pull request raises LGT03 so the push runs exclusive.
--
-- The previous release calls legion_take_exclusive, which this migration leaves alone. Stop the
-- daemons before restoring C1's two function signatures from 20261212082621_tree_locks.
--
-- begin;
-- drop function if exists legion_take_trees(text, text[], text[], text[], text[], int[], text[], text[], text[]);
-- drop function if exists legion_tree_scope(text[], text[], text[], text[], int[], text[], text[], text[]);
-- create function legion_tree_scope(p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[], p_claims text[])
-- returns text[] language plpgsql stable as $$
-- declare
--   result text[];
-- begin
--   if exists (select 1 from unnest(p_issues) k where not exists (select 1 from issues i where i.key = k)) then
--     raise exception using errcode = 'LGT03', message = 'legion tree scope: an issue it names is not recorded';
--   end if;
--   if exists (select 1 from unnest(p_pr_repos, p_pr_numbers) pr(repo, number) where not exists (
--       select 1 from pull_requests p join issues i on i.key = p.issue where lower(p.repo) = lower(pr.repo) and p.number = pr.number)) then
--     raise exception using errcode = 'LGT03', message = 'legion tree scope: a pull request it names is not recorded';
--   end if;
--   select coalesce(array_agg(t order by t), '{}') into result from (
--     select tree as t from issues where key = any(p_issues) or key = any(p_optional_issues)
--     union select unnest(p_trees)
--     union select i.tree from unnest(p_pr_repos, p_pr_numbers) pr(repo, number)
--       join pull_requests p on lower(p.repo) = lower(pr.repo) and p.number = pr.number join issues i on i.key = p.issue
--     union select tree from claims where token = any(p_claims)) s;
--   return result;
-- end $$;
-- create function legion_take_trees(p_project text, p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[], p_claims text[])
-- returns text[] language plpgsql as $$
-- declare
--   resolved text[];
--   again text[];
--   h int;
-- begin
--   perform pg_advisory_xact_lock_shared(1208004, hashtext(p_project));
--   resolved := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims);
--   for h in select distinct hashtext('tree/' || t) from unnest(resolved) t order by 1 loop
--     perform pg_advisory_xact_lock(1208003, h);
--   end loop;
--   again := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims);
--   if again is distinct from resolved then
--     raise exception using errcode = 'LGT02', message = format('legion tree scope moved from %s to %s while its keys were taken', resolved, again);
--   end if;
--   perform set_config('legion.fence', 'trees:' || array_to_string(resolved, ','), true);
--   return resolved;
-- end $$;
-- delete from schema_version where version = 20261222045321;
-- commit;
drop function legion_take_trees(text, text[], text[], text[], text[], int[], text[]);
drop function legion_tree_scope(text[], text[], text[], text[], int[], text[]);

create function legion_tree_scope(p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[], p_claims text[],
    p_head_repos text[], p_head_branches text[])
returns text[] language plpgsql stable as $$
declare
  result text[];
begin
  if exists (select 1 from unnest(p_issues) k where not exists (select 1 from issues i where i.key = k)) then
    raise exception using errcode = 'LGT03', message = 'legion tree scope: an issue it names is not recorded';
  end if;
  if exists (select 1 from unnest(p_pr_repos, p_pr_numbers) pr(repo, number) where not exists (
      select 1 from pull_requests p join issues i on i.key = p.issue where lower(p.repo) = lower(pr.repo) and p.number = pr.number)) then
    raise exception using errcode = 'LGT03', message = 'legion tree scope: a pull request it names is not recorded';
  end if;
  if exists (select 1 from unnest(p_head_repos, p_head_branches) h(repo, branch) where not exists (
      select 1 from pull_requests p join issues i on i.key = p.issue where lower(p.repo) = lower(h.repo) and p.branch = h.branch)) then
    raise exception using errcode = 'LGT03', message = 'legion tree scope: no pull request is recorded on a head it names';
  end if;
  select coalesce(array_agg(t order by t), '{}') into result from (
    select tree as t from issues where key = any(p_issues) or key = any(p_optional_issues)
    union select unnest(p_trees)
    union select i.tree from unnest(p_pr_repos, p_pr_numbers) pr(repo, number)
      join pull_requests p on lower(p.repo) = lower(pr.repo) and p.number = pr.number join issues i on i.key = p.issue
    union select i.tree from unnest(p_head_repos, p_head_branches) h(repo, branch)
      join pull_requests p on lower(p.repo) = lower(h.repo) and p.branch = h.branch join issues i on i.key = p.issue
    union select tree from claims where token = any(p_claims)) s;
  return result;
end $$;

create function legion_take_trees(p_project text, p_issues text[], p_optional_issues text[], p_trees text[], p_pr_repos text[], p_pr_numbers int[],
    p_claims text[], p_head_repos text[], p_head_branches text[])
returns text[] language plpgsql as $$
declare
  resolved text[];
  again text[];
  h int;
begin
  perform pg_advisory_xact_lock_shared(1208004, hashtext(p_project));
  resolved := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
  for h in select distinct hashtext('tree/' || t) from unnest(resolved) t order by 1 loop
    perform pg_advisory_xact_lock(1208003, h);
  end loop;
  again := legion_tree_scope(p_issues, p_optional_issues, p_trees, p_pr_repos, p_pr_numbers, p_claims, p_head_repos, p_head_branches);
  if again is distinct from resolved then
    raise exception using errcode = 'LGT02', message = format('legion tree scope moved from %s to %s while its keys were taken', resolved, again);
  end if;
  perform set_config('legion.fence', 'trees:' || array_to_string(resolved, ','), true);
  return resolved;
end $$;
