-- begin;
-- do $way_back$
-- declare
--   started constant timestamptz := clock_timestamp();
--   budget constant interval := interval '15 seconds';
--   pause double precision := 0.1;
--   previous constant text := current_setting('lock_timeout');
-- begin
--   perform set_config('lock_timeout', '500ms', true);
--   loop
--     begin
--       drop trigger if exists selected_claims_dirty on claims;
--       drop trigger if exists selected_claims_dirty on issues;
--       drop trigger if exists selected_claims_dirty on phases;
--       drop trigger if exists selected_claims_dirty on step_starts;
--       drop trigger if exists selected_claims_dirty on slots;
--       drop trigger if exists selected_claims_dirty on tree_lifecycles;
--       drop trigger if exists selected_claims_pending on outbox;
--       drop function if exists selected_claims_mark_dirty();
--       drop function if exists selected_claims_mark_issue(text, boolean);
--       drop function if exists selected_claims_mark_owner(text, boolean, text, boolean);
--       drop function if exists selected_claims_mark_pending();
--       drop table if exists selected_claim_states;
--       alter table state_publication drop column if exists claims_visible_at,
--         drop column if exists claim_project, drop column if exists claim_run,
--         drop column if exists claims_enabled;
--       drop index if exists outbox_state_unsequenced;
--       drop index if exists outbox_project_kind_due;
--       create index outbox_project_kind_due on outbox (project, kind, next_at)
--         where kind in ('supervise', 'issue_suspend', 'linger_close', 'workspace_remove',
--           'gate_seed', 'pending_basis_seed', 'reparent_seed', 'check_wake', 'check_bound',
--           'wait_due', 'core_point');
--       exit;
--     exception when lock_not_available then
--       if clock_timestamp() - started >= budget then
--         raise;
--       end if;
--       perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
--       pause := least(pause * 2, 2);
--     end;
--   end loop;
--   perform set_config('lock_timeout', previous, true);
-- end $way_back$;
-- delete from outbox where kind = 'selected_claims_refresh';
-- delete from schema_version where version = 20261229083200;
-- commit;

create table selected_claim_states (
  project text not null,
  issue text not null,
  states jsonb not null default '{}',
  trees text[] not null default '{}',
  unrecorded boolean not null default false
);

create index selected_claim_states_trees on selected_claim_states using gin (trees);
create index selected_claim_states_issue on selected_claim_states (issue);
create index selected_claim_states_project on selected_claim_states (project);

create function selected_claims_mark_owner(issue_key text, include_descendants boolean, owner_key text, is_token boolean)
returns void language plpgsql as $$
begin
  if issue_key is null or issue_key = '' or owner_key is null or owner_key = '' then return; end if;
  if coalesce(current_setting('legion.selected_claims_dirty', true), '') <> 'on' then
    if to_regclass('pg_temp.legion_selected_claim_issues') is null then
      create temporary table pg_temp.legion_selected_claim_issues (
        issue text not null,
        owner text not null,
        token_owner boolean not null,
        descendants boolean not null
      ) on commit delete rows;
    end if;
    perform set_config('legion.selected_claims_dirty', 'on', true);
  end if;
  insert into pg_temp.legion_selected_claim_issues (issue, owner, token_owner, descendants)
    values (issue_key, owner_key, is_token, include_descendants);
end
$$;

create function selected_claims_mark_issue(issue_key text, include_descendants boolean) returns void language plpgsql as $$
begin
  perform selected_claims_mark_owner(issue_key, include_descendants, i.project, false)
    from issues i where i.key = issue_key;
end
$$;

create function selected_claims_mark_dirty() returns trigger language plpgsql as $$
declare
  before_row jsonb;
  after_row jsonb;
  before_issue text;
  after_issue text;
  descendants boolean := false;
begin
  if tg_op = 'UPDATE' and tg_table_name in ('step_starts', 'phases') then
    before_row := to_jsonb(old);
    after_row := to_jsonb(new);
  end if;
  case tg_table_name
    when 'claims' then
      if tg_op = 'UPDATE' and row(old.token, old.project, old.tree, old.issue, old.role, old.state, old.over)
          is not distinct from row(new.token, new.project, new.tree, new.issue, new.role, new.state, new.over) then
        return null;
      end if;
      if tg_op <> 'INSERT' then
        perform selected_claims_mark_owner(old.issue, false, old.project, true);
      end if;
      if tg_op <> 'DELETE' then
        perform selected_claims_mark_owner(new.issue, false, new.project, true);
      end if;
      return null;
    when 'step_starts' then
      if tg_op = 'UPDATE' and row(before_row->'issue', before_row->'generation', before_row->'task', before_row->'kind',
          before_row->'attempt', before_row->'claim', before_row->'entry', before_row->'role')
          is not distinct from row(after_row->'issue', after_row->'generation', after_row->'task', after_row->'kind',
            after_row->'attempt', after_row->'claim', after_row->'entry', after_row->'role') then
        return null;
      end if;
    when 'phases' then
      if tg_op = 'UPDATE' and row(before_row->'issue', before_row->'role', before_row->'source', before_row->'entry', before_row->'claim')
          is not distinct from row(after_row->'issue', after_row->'role', after_row->'source', after_row->'entry', after_row->'claim') then
        return null;
      end if;
    when 'issues' then
      if tg_op = 'UPDATE' and row(old.key, old.project, old.tree, old.phase, old.status, old.linger_until)
          is not distinct from row(new.key, new.project, new.tree, new.phase, new.status, new.linger_until) then
        return null;
      end if;
      if tg_op <> 'INSERT' then
        perform selected_claims_mark_owner(old.key, true, old.project, false);
      end if;
      if tg_op <> 'DELETE' then
        perform selected_claims_mark_owner(new.key, true, new.project, false);
      end if;
      return null;
    when 'slots' then
      if tg_op = 'UPDATE' and old.issue is not distinct from new.issue then return null; end if;
      descendants := true;
    when 'tree_lifecycles' then
      if tg_op = 'UPDATE' and row(old.project, old.tree, old.authority, old.cleanup_confirmed_at)
          is not distinct from row(new.project, new.tree, new.authority, new.cleanup_confirmed_at) then
        return null;
      end if;
      if tg_op <> 'INSERT' then
        perform selected_claims_mark_owner(old.tree, true, old.project, true);
      end if;
      if tg_op <> 'DELETE' then
        perform selected_claims_mark_owner(new.tree, true, new.project, true);
      end if;
      return null;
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

do $selected_claims$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  previous constant text := current_setting('lock_timeout');
begin
  perform set_config('lock_timeout', '500ms', true);
  loop
    begin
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
      create index outbox_state_unsequenced on outbox (issue)
        where state_seq is null and kind in ('state_change', 'state_admission', 'state_boot');
      create function selected_claims_mark_pending() returns trigger language plpgsql as $pending$
      begin
        perform set_config('legion.selected_claims_pending', 'on', true);
        return null;
      end $pending$;
      create trigger selected_claims_pending after insert on outbox
        for each row when (new.kind in ('state_change', 'state_admission', 'state_boot'))
        execute function selected_claims_mark_pending();
      alter table state_publication add column claims_visible_at timestamptz,
        add column claim_project text,
        add column claim_run text,
        add column claims_enabled boolean not null default false;
      exit;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
  perform set_config('lock_timeout', previous, true);
end $selected_claims$;
