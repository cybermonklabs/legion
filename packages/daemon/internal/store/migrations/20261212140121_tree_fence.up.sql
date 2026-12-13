-- 20261212140121_tree_fence.up.sql — the write fence: a transaction that holds tree keys writes
-- only rows of the trees it holds.
--
-- legion_take_trees (20261212082621_tree_locks) sets the transaction-local setting legion.fence to
-- `trees:<the roots it holds>`, and to `trees:` under a scope of no tree. Each table that holds
-- tree state gets an after-row trigger, <table>_tree_fence, that calls legion_tree_fence with its
-- fence class (internal/record's FenceClasses): the kind, and the columns that name the row's
-- tree, an issue whose record names it, a claim whose claim names it, or a pull request whose
-- recorded issue names it. tg_argv is zero-based: tg_argv[0] is the kind and tg_argv[1:tg_nargs - 1]
-- the columns. Under a fence, the function finds the tree of each row a write makes or removes,
-- the old row's and the new one's on an update, and raises SQLSTATE LGT01 where the row's tree is
-- not one the transaction holds, or where it finds no tree. A table of the exclusive class names
-- no tree, so every write of it under a fence raises. An outbox row of a state kind is a row of no
-- tree that every transaction may write, so the function passes it. treelock.Next answers LGT01
-- by running the write again under the exclusive barrier.
--
-- A row a delete removes whose tree the function cannot find passes where legion_fence_cascades
-- answers true for its table and class columns: a foreign key that is validated, not deferrable
-- and ON DELETE CASCADE, over columns that hold every class column, leads to a table a
-- legion_tree_fence trigger fences. Such a key holds at the end of every statement, so the row can
-- lose the row it names only in the statement that deletes that row, and that delete cascades to
-- it: the parent row's own trigger judged its tree in the same statement (issues and claims by
-- their tree column, any other fenced table by its own class, one level or more). Without this, a
-- delete of an issue or a claim of a held tree would be refused for its own cascaded rows, whose
-- triggers run after their parent is gone. pg_trigger_depth() cannot tell such a row from one a
-- statement deletes directly: the cascaded row's trigger runs at depth 1, as a direct delete's
-- does. A key added NOT VALID can leave an orphan behind, so it does not count, and an orphan's
-- own delete is still refused. An update's rows are not passed this way: a rename of a pull
-- request cascades to its settled heads, whose old rows name the old repository, and is refused,
-- so it runs again exclusive (the rename pass runs exclusive).
--
-- Where the setting is unset or empty the function returns at once: every transaction that takes
-- the exclusive barrier, and every one that takes nothing, which is every transaction of the
-- daemon until facts take tree scopes. The cost there is one current_setting per row written.
--
-- Creating a trigger reads no row, but it takes the table's ShareRowExclusive lock until the
-- migration commits, which waits for every write in flight on that table and holds every new one
-- back meanwhile. Daemons of several projects can share one database, and the project's hold does
-- not exclude another project's writer: a lock wait behind it holds the 67 tables locked before,
-- and that writer's next write to one of them deadlocks with the migration. lock_timeout ends any
-- one wait at 500 ms, below the deadlock check's 1 s (deadlock_timeout), so the migration fails
-- first, lets every table go, and returns its error from the boot (internal/daemon's run), which
-- the daemon's restart retries.
--
-- The way back drops both functions and, with legion_tree_fence, every trigger that calls it. A
-- release before this one sets no fence, so it writes the same with the triggers in place or gone.
--
-- begin;
-- drop function if exists legion_tree_fence() cascade;
-- drop function if exists legion_fence_cascades(oid, text[]);
-- delete from schema_version where version = 20261212140121;
-- commit;
set local lock_timeout = '500ms';

create function legion_fence_cascades(relid oid, columns text[]) returns boolean language sql stable as $$
  select exists (
    select 1 from pg_constraint k
    where k.conrelid = relid and k.contype = 'f' and k.confdeltype = 'c' and not k.condeferrable and k.convalidated
      and columns <@ array(select a.attname::text from unnest(k.conkey) c(attnum)
        join pg_attribute a on a.attrelid = k.conrelid and a.attnum = c.attnum)
      and exists (select 1 from pg_trigger t join pg_proc p on p.oid = t.tgfoid
        where t.tgrelid = k.confrelid and p.proname = 'legion_tree_fence'))
$$;

create function legion_tree_fence() returns trigger language plpgsql as $$
declare
  fence text := current_setting('legion.fence', true);
  held text[];
  rec jsonb;
  tree text;
begin
  if fence is null or fence = '' then
    return null;
  end if;
  held := string_to_array(substr(fence, length('trees:') + 1), ',');
  foreach rec in array case tg_op when 'INSERT' then array[to_jsonb(new)] when 'DELETE' then array[to_jsonb(old)]
                              else array[to_jsonb(old), to_jsonb(new)] end loop
    if tg_table_name = 'outbox' and rec->>'kind' in ('state_change', 'state_admission', 'state_boot') then
      continue;
    end if;
    tree := case tg_argv[0]
      when 'tree' then rec->>tg_argv[1]
      when 'issue' then (select i.tree from issues i where i.key = rec->>tg_argv[1])
      when 'claim' then (select c.tree from claims c where c.token = rec->>tg_argv[1])
      when 'pull_request' then (select i.tree from pull_requests p join issues i on i.key = p.issue
        where lower(p.repo) = lower(rec->>tg_argv[1]) and p.number = (rec->>tg_argv[2])::int)
    end;
    if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
        and legion_fence_cascades(tg_relid, tg_argv[1:tg_nargs - 1]) then
      continue;
    end if;
    if tree is null or not (tree = any(held)) then
      raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
        tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
    end if;
  end loop;
  return null;
end $$;

create trigger issues_tree_fence after insert or update or delete on issues for each row execute function legion_tree_fence('tree', 'tree');
create trigger claims_tree_fence after insert or update or delete on claims for each row execute function legion_tree_fence('tree', 'tree');
create trigger tree_lifecycles_tree_fence after insert or update or delete on tree_lifecycles for each row execute function legion_tree_fence('tree', 'tree');
create trigger handovers_tree_fence after insert or update or delete on handovers for each row execute function legion_tree_fence('tree', 'tree');
create trigger children_first_notices_tree_fence after insert or update or delete on children_first_notices for each row execute function legion_tree_fence('tree', 'tree');
create trigger architect_stalled_notices_tree_fence after insert or update or delete on architect_stalled_notices for each row execute function legion_tree_fence('tree', 'tree');
create trigger run_retros_tree_fence after insert or update or delete on run_retros for each row execute function legion_tree_fence('tree', 'tree');
create trigger step_starts_rollback_tree_fence after insert or update or delete on step_starts_rollback for each row execute function legion_tree_fence('tree', 'tree');
create trigger production_checks_tree_fence after insert or update or delete on production_checks for each row execute function legion_tree_fence('tree', 'tree');
create trigger branch_refusals_tree_fence after insert or update or delete on branch_refusals for each row execute function legion_tree_fence('issue', 'issue');
create trigger child_release_retries_tree_fence after insert or update or delete on child_release_retries for each row execute function legion_tree_fence('issue', 'issue');
create trigger cleared_pull_requests_tree_fence after insert or update or delete on cleared_pull_requests for each row execute function legion_tree_fence('issue', 'issue');
create trigger close_reads_tree_fence after insert or update or delete on close_reads for each row execute function legion_tree_fence('issue', 'issue');
create trigger defects_tree_fence after insert or update or delete on defects for each row execute function legion_tree_fence('issue', 'issue');
create trigger design_gates_tree_fence after insert or update or delete on design_gates for each row execute function legion_tree_fence('issue', 'issue');
create trigger design_news_inherited_tree_fence after insert or update or delete on design_news_inherited for each row execute function legion_tree_fence('issue', 'issue');
create trigger design_news_told_tree_fence after insert or update or delete on design_news_told for each row execute function legion_tree_fence('issue', 'issue');
create trigger handed_over_roots_tree_fence after insert or update or delete on handed_over_roots for each row execute function legion_tree_fence('issue', 'issue');
create trigger idle_release_declines_tree_fence after insert or update or delete on idle_release_declines for each row execute function legion_tree_fence('issue', 'issue');
create trigger issue_holds_tree_fence after insert or update or delete on issue_holds for each row execute function legion_tree_fence('issue', 'issue');
create trigger issue_plans_tree_fence after insert or update or delete on issue_plans for each row execute function legion_tree_fence('issue', 'issue');
create trigger issue_pod_disks_tree_fence after insert or update or delete on issue_pod_disks for each row execute function legion_tree_fence('issue', 'issue');
create trigger issue_releases_tree_fence after insert or update or delete on issue_releases for each row execute function legion_tree_fence('issue', 'issue');
create trigger outbox_tree_fence after insert or update or delete on outbox for each row execute function legion_tree_fence('issue', 'issue');
create trigger parked_decisions_tree_fence after insert or update or delete on parked_decisions for each row execute function legion_tree_fence('issue', 'issue');
create trigger phases_tree_fence after insert or update or delete on phases for each row execute function legion_tree_fence('issue', 'issue');
create trigger plan_branches_tree_fence after insert or update or delete on plan_branches for each row execute function legion_tree_fence('issue', 'issue');
create trigger plan_key_names_tree_fence after insert or update or delete on plan_key_names for each row execute function legion_tree_fence('issue', 'issue');
create trigger plan_steps_tree_fence after insert or update or delete on plan_steps for each row execute function legion_tree_fence('issue', 'issue');
create trigger plan_tasks_tree_fence after insert or update or delete on plan_tasks for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_holds_tree_fence after insert or update or delete on pod_holds for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_release_give_ups_tree_fence after insert or update or delete on pod_release_give_ups for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_releases_tree_fence after insert or update or delete on pod_releases for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_replacements_tree_fence after insert or update or delete on pod_replacements for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_resumes_tree_fence after insert or update or delete on pod_resumes for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_volume_notices_tree_fence after insert or update or delete on pod_volume_notices for each row execute function legion_tree_fence('issue', 'issue');
create trigger pod_wake_backstops_tree_fence after insert or update or delete on pod_wake_backstops for each row execute function legion_tree_fence('issue', 'issue');
create trigger project_pause_pod_holds_tree_fence after insert or update or delete on project_pause_pod_holds for each row execute function legion_tree_fence('issue', 'issue');
create trigger project_pause_stops_tree_fence after insert or update or delete on project_pause_stops for each row execute function legion_tree_fence('issue', 'issue');
create trigger published_controller_notices_tree_fence after insert or update or delete on published_controller_notices for each row execute function legion_tree_fence('issue', 'issue');
create trigger pull_request_links_tree_fence after insert or update or delete on pull_request_links for each row execute function legion_tree_fence('issue', 'issue');
create trigger pull_requests_tree_fence after insert or update or delete on pull_requests for each row execute function legion_tree_fence('issue', 'issue');
create trigger readmitted_approvals_tree_fence after insert or update or delete on readmitted_approvals for each row execute function legion_tree_fence('issue', 'issue');
create trigger repo_notes_tree_fence after insert or update or delete on repo_notes for each row execute function legion_tree_fence('issue', 'issue');
create trigger root_asks_tree_fence after insert or update or delete on root_asks for each row execute function legion_tree_fence('issue', 'issue');
create trigger slot_waits_tree_fence after insert or update or delete on slot_waits for each row execute function legion_tree_fence('issue', 'issue');
create trigger status_write_ids_tree_fence after insert or update or delete on status_write_ids for each row execute function legion_tree_fence('issue', 'issue');
create trigger step_starts_tree_fence after insert or update or delete on step_starts for each row execute function legion_tree_fence('issue', 'issue');
create trigger workspace_no_reader_observations_tree_fence after insert or update or delete on workspace_no_reader_observations for each row execute function legion_tree_fence('issue', 'issue');
create trigger workspace_release_confirmations_tree_fence after insert or update or delete on workspace_release_confirmations for each row execute function legion_tree_fence('issue', 'issue');
create trigger experiment_assignments_tree_fence after insert or update or delete on experiment_assignments for each row execute function legion_tree_fence('issue', 'issue_key');
create trigger claim_capabilities_tree_fence after insert or update or delete on claim_capabilities for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger claim_launches_tree_fence after insert or update or delete on claim_launches for each row execute function legion_tree_fence('claim', 'claim');
create trigger claim_sessions_tree_fence after insert or update or delete on claim_sessions for each row execute function legion_tree_fence('claim', 'claim');
create trigger pending_task_deliveries_tree_fence after insert or update or delete on pending_task_deliveries for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger fleet_alert_lines_tree_fence after insert or update or delete on fleet_alert_lines for each row execute function legion_tree_fence('claim', 'claim_token');
create trigger pull_request_settled_heads_tree_fence after insert or update or delete on pull_request_settled_heads for each row execute function legion_tree_fence('pull_request', 'repo', 'number');
create trigger slots_tree_fence after insert or update or delete on slots for each row execute function legion_tree_fence('exclusive');
create trigger controllers_tree_fence after insert or update or delete on controllers for each row execute function legion_tree_fence('exclusive');
create trigger daemon_boot_tree_fence after insert or update or delete on daemon_boot for each row execute function legion_tree_fence('exclusive');
create trigger dispatch_issue_refills_tree_fence after insert or update or delete on dispatch_issue_refills for each row execute function legion_tree_fence('exclusive');
create trigger project_pauses_tree_fence after insert or update or delete on project_pauses for each row execute function legion_tree_fence('exclusive');
create trigger project_p0_bound_changes_tree_fence after insert or update or delete on project_p0_bound_changes for each row execute function legion_tree_fence('exclusive');
create trigger state_admission_blocks_tree_fence after insert or update or delete on state_admission_blocks for each row execute function legion_tree_fence('exclusive');
create trigger design_changes_tree_fence after insert or update or delete on design_changes for each row execute function legion_tree_fence('exclusive');
create trigger design_history_unread_tree_fence after insert or update or delete on design_history_unread for each row execute function legion_tree_fence('exclusive');
create trigger design_gate_verdict_boots_tree_fence after insert or update or delete on design_gate_verdict_boots for each row execute function legion_tree_fence('exclusive');
create trigger listener_reports_tree_fence after insert or update or delete on listener_reports for each row execute function legion_tree_fence('exclusive');
