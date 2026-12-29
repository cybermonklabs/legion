-- begin;
-- drop trigger if exists selected_claims_dirty on claims;
-- drop trigger if exists selected_claims_dirty on issues;
-- drop trigger if exists selected_claims_dirty on phases;
-- drop trigger if exists selected_claims_dirty on step_starts;
-- drop trigger if exists selected_claims_dirty on slots;
-- drop trigger if exists selected_claims_dirty on tree_lifecycles;
-- drop function if exists selected_claims_mark_dirty();
-- drop function if exists selected_claims_mark_issue(text, boolean);
-- drop table if exists selected_claim_states;
-- delete from outbox where kind = 'selected_claims_refresh';
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'linger_close', 'workspace_remove',
--     'gate_seed', 'pending_basis_seed', 'reparent_seed', 'check_wake', 'check_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261229083200;
-- commit;

create table selected_claim_states (
  project text not null,
  issue text not null,
  states jsonb not null default '{}',
  trees text[] not null default '{}',
  revision bigint not null default 0,
  primary key (project, issue)
);

create index selected_claim_states_trees on selected_claim_states using gin (trees);

create function selected_claims_mark_issue(issue_key text, include_descendants boolean) returns void language plpgsql as $$
begin
  if issue_key is null or issue_key = '' then return; end if;
  if coalesce(current_setting('legion.selected_claims_dirty', true), '') <> 'on' then
    if to_regclass('pg_temp.legion_selected_claim_issues') is null then
      create temporary table pg_temp.legion_selected_claim_issues (
        issue text primary key,
        descendants boolean not null
      ) on commit delete rows;
    end if;
    perform set_config('legion.selected_claims_dirty', 'on', true);
  end if;
  insert into pg_temp.legion_selected_claim_issues as marked (issue, descendants)
    values (issue_key, include_descendants)
  on conflict (issue) do update set descendants = true
    where excluded.descendants and not marked.descendants;
end
$$;

create function selected_claims_mark_dirty() returns trigger language plpgsql as $$
declare
  before_issue text;
  after_issue text;
  descendants boolean := false;
begin
  case tg_table_name
    when 'claims' then
      if tg_op = 'UPDATE' and row(old.token, old.project, old.tree, old.issue, old.role, old.state, old.over)
          is not distinct from row(new.token, new.project, new.tree, new.issue, new.role, new.state, new.over) then
        return null;
      end if;
    when 'step_starts' then
      if tg_op = 'UPDATE' and row(old.issue, old.generation, old.task, old.kind, old.attempt, old.claim, old.entry, old.role)
          is not distinct from row(new.issue, new.generation, new.task, new.kind, new.attempt, new.claim, new.entry, new.role) then
        return null;
      end if;
    when 'phases' then
      if tg_op = 'UPDATE' and row(old.issue, old.role, old.source, old.entry, old.claim)
          is not distinct from row(new.issue, new.role, new.source, new.entry, new.claim) then
        return null;
      end if;
    when 'issues' then
      if tg_op = 'UPDATE' and row(old.key, old.project, old.tree, old.phase, old.status, old.linger_until)
          is not distinct from row(new.key, new.project, new.tree, new.phase, new.status, new.linger_until) then
        return null;
      end if;
      if tg_op <> 'INSERT' then before_issue := old.key; end if;
      if tg_op <> 'DELETE' then after_issue := new.key; end if;
      descendants := true;
    when 'slots' then
      if tg_op = 'UPDATE' and old.issue is not distinct from new.issue then return null; end if;
      descendants := true;
    when 'tree_lifecycles' then
      if tg_op = 'UPDATE' and row(old.project, old.tree, old.authority, old.cleanup_confirmed_at)
          is not distinct from row(new.project, new.tree, new.authority, new.cleanup_confirmed_at) then
        return null;
      end if;
      if tg_op <> 'INSERT' then before_issue := old.tree; end if;
      if tg_op <> 'DELETE' then after_issue := new.tree; end if;
      descendants := true;
  end case;
  if tg_table_name not in ('issues', 'tree_lifecycles') then
    if tg_op <> 'INSERT' then before_issue := old.issue; end if;
    if tg_op <> 'DELETE' then after_issue := new.issue; end if;
  end if;
  perform selected_claims_mark_issue(before_issue, descendants);
  perform selected_claims_mark_issue(after_issue, descendants);
  return null;
end
$$;

create trigger selected_claims_dirty after insert or update or delete on claims
  for each row execute function selected_claims_mark_dirty();
create trigger selected_claims_dirty after insert or update or delete on issues
  for each row execute function selected_claims_mark_dirty();
create trigger selected_claims_dirty after insert or update or delete on phases
  for each row execute function selected_claims_mark_dirty();
create trigger selected_claims_dirty after insert or update or delete on step_starts
  for each row execute function selected_claims_mark_dirty();
create trigger selected_claims_dirty after insert or update or delete on slots
  for each row execute function selected_claims_mark_dirty();
create trigger selected_claims_dirty after insert or update or delete on tree_lifecycles
  for each row execute function selected_claims_mark_dirty();

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'linger_close', 'workspace_remove',
    'gate_seed', 'pending_basis_seed', 'reparent_seed', 'check_wake', 'check_bound',
    'wait_due', 'core_point', 'selected_claims_refresh');
