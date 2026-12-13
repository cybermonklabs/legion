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
-- answers true for its table and class: a foreign key that is validated, not deferrable and ON
-- DELETE CASCADE, over columns that hold every class column, maps those columns onto the class's
-- parent key (issues.key, claims.token, or pull_requests' repo and number), or onto the same
-- class's columns of a fenced table whose own rows pass the same way. Such a key holds at the end
-- of every statement, so the row can lose the row it names only in the statement that deletes
-- that row, and that delete cascades to it. Following the chain to the parent key means the row
-- that names the tree (an issue's by its tree column, a claim's by its tree column, a pull
-- request's by its issue) was deleted in the same statement, and its own trigger judged that tree.
-- A chain that never reaches the parent key passes nothing: plan_steps cascades from plan_tasks,
-- which cascades from issue_plans, which has no key to issues, so a plan of an issue with no
-- record is refused. Without this, a delete of an issue or a claim of a held tree would be refused
-- for its own cascaded rows, whose triggers run after their parent is gone. pg_trigger_depth()
-- cannot tell such a row from one a statement deletes directly: the cascaded row's trigger runs at
-- depth 1, as a direct delete's does. A key added NOT VALID can leave an orphan behind, so it does
-- not count, and an orphan's own delete is still refused. An update's rows are not passed this
-- way: a rename of a pull request cascades to its settled heads, whose old rows name the old
-- repository, and is refused, so it runs again exclusive (the rename pass runs exclusive).
--
-- Where the setting is unset or empty the function returns at once: every transaction that takes
-- the exclusive barrier, and every one that takes nothing, which is every transaction of the
-- daemon until facts take tree scopes. The cost there is one current_setting per row written.
--
-- Creating a trigger reads no row, but it takes the table's ShareRowExclusive lock until the
-- migration commits, which waits for every write in flight on that table and holds every new one
-- back meanwhile. Daemons of several projects can share one database, and the project's hold does
-- not exclude another project's writer: a lock wait behind it holds the tables locked before, and
-- that writer's next write to one of them deadlocks with the migration. So the triggers are made
-- in tries. lock_timeout ends any one lock wait at 500 ms, below the deadlock check's 1 s
-- (deadlock_timeout); the try then rolls back to its savepoint, which drops the triggers it made
-- and lets every table go, and the next try starts after a pause that doubles from 100 ms to at
-- most 2 s, and never runs past 15 s from the first try. A lock timeout at or after 15 s fails the
-- migration with SQLSTATE 55P03, and the boot returns its error (internal/daemon's run), which the
-- daemon's restart retries. So the migration holds no table for longer than one try, and waits
-- for a writer for at most 15 s and one more try's 500 ms lock wait, which fits the boot's 30 s.
--
-- The way back drops both functions and, with legion_tree_fence, every trigger that calls it. A
-- release before this one sets no fence, so it writes the same with the triggers in place or gone.
--
-- begin;
-- drop function if exists legion_tree_fence() cascade;
-- drop function if exists legion_fence_cascades(oid, text, text[]);
-- delete from schema_version where version = 20261212140121;
-- commit;
set local lock_timeout = '500ms';

create function legion_fence_cascades(relid oid, kind text, columns text[]) returns boolean
language plpgsql stable as $$
declare
  -- The class's parent and its key. PL/pgSQL reads an IF's condition up to its first THEN, so
  -- these are set here rather than written as CASE expressions in the condition.
  parent regclass := case kind when 'issue' then 'issues'::regclass when 'claim' then 'claims'::regclass
    else 'pull_requests'::regclass end;
  parent_key text[] := case kind when 'issue' then array['key'] when 'claim' then array['token']
    else array['repo', 'number'] end;
  k record;
  mapped text[];
begin
  for k in
    select c.confrelid,
      array(select a.attname::text from unnest(c.conkey) with ordinality u(attnum, n)
        join pg_attribute a on a.attrelid = c.conrelid and a.attnum = u.attnum order by u.n) as child_columns,
      array(select a.attname::text from unnest(c.confkey) with ordinality u(attnum, n)
        join pg_attribute a on a.attrelid = c.confrelid and a.attnum = u.attnum order by u.n) as parent_columns
    from pg_constraint c
    where c.conrelid = relid and c.contype = 'f' and c.confdeltype = 'c' and not c.condeferrable and c.convalidated
  loop
    if not columns <@ k.child_columns then
      continue;
    end if;
    mapped := array(select k.parent_columns[array_position(k.child_columns, col)] from unnest(columns) with ordinality u(col, n) order by u.n);
    if k.confrelid = parent and mapped = parent_key then
      return true;
    end if;
    if k.confrelid <> relid
        and exists (select 1 from pg_trigger t join pg_proc p on p.oid = t.tgfoid
          where t.tgrelid = k.confrelid and p.proname = 'legion_tree_fence'
            and encode(t.tgargs, 'escape') = array_to_string(kind || mapped, '\000') || '\000')
        and legion_fence_cascades(k.confrelid, kind, mapped) then
      return true;
    end if;
  end loop;
  return false;
end $$;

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
        and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
      continue;
    end if;
    if tree is null or not (tree = any(held)) then
      raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
        tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
    end if;
  end loop;
  return null;
end $$;

do $fence$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  fenced record;
begin
  loop
    begin
      for fenced in select * from (values
      ('issues',                           array['tree', 'tree']),
      ('claims',                           array['tree', 'tree']),
      ('tree_lifecycles',                  array['tree', 'tree']),
      ('handovers',                        array['tree', 'tree']),
      ('children_first_notices',           array['tree', 'tree']),
      ('architect_stalled_notices',        array['tree', 'tree']),
      ('run_retros',                       array['tree', 'tree']),
      ('step_starts_rollback',             array['tree', 'tree']),
      ('production_checks',                array['tree', 'tree']),
      ('branch_refusals',                  array['issue', 'issue']),
      ('child_release_retries',            array['issue', 'issue']),
      ('cleared_pull_requests',            array['issue', 'issue']),
      ('close_reads',                      array['issue', 'issue']),
      ('defects',                          array['issue', 'issue']),
      ('design_gates',                     array['issue', 'issue']),
      ('design_news_inherited',            array['issue', 'issue']),
      ('design_news_told',                 array['issue', 'issue']),
      ('handed_over_roots',                array['issue', 'issue']),
      ('idle_release_declines',            array['issue', 'issue']),
      ('issue_holds',                      array['issue', 'issue']),
      ('issue_plans',                      array['issue', 'issue']),
      ('issue_pod_disks',                  array['issue', 'issue']),
      ('issue_releases',                   array['issue', 'issue']),
      ('outbox',                           array['issue', 'issue']),
      ('parked_decisions',                 array['issue', 'issue']),
      ('phases',                           array['issue', 'issue']),
      ('plan_branches',                    array['issue', 'issue']),
      ('plan_key_names',                   array['issue', 'issue']),
      ('plan_steps',                       array['issue', 'issue']),
      ('plan_tasks',                       array['issue', 'issue']),
      ('pod_holds',                        array['issue', 'issue']),
      ('pod_release_give_ups',             array['issue', 'issue']),
      ('pod_releases',                     array['issue', 'issue']),
      ('pod_replacements',                 array['issue', 'issue']),
      ('pod_resumes',                      array['issue', 'issue']),
      ('pod_volume_notices',               array['issue', 'issue']),
      ('pod_wake_backstops',               array['issue', 'issue']),
      ('project_pause_pod_holds',          array['issue', 'issue']),
      ('project_pause_stops',              array['issue', 'issue']),
      ('published_controller_notices',     array['issue', 'issue']),
      ('pull_request_links',               array['issue', 'issue']),
      ('pull_requests',                    array['issue', 'issue']),
      ('readmitted_approvals',             array['issue', 'issue']),
      ('repo_notes',                       array['issue', 'issue']),
      ('root_asks',                        array['issue', 'issue']),
      ('slot_waits',                       array['issue', 'issue']),
      ('status_write_ids',                 array['issue', 'issue']),
      ('step_starts',                      array['issue', 'issue']),
      ('workspace_no_reader_observations', array['issue', 'issue']),
      ('workspace_release_confirmations',  array['issue', 'issue']),
      ('experiment_assignments',           array['issue', 'issue_key']),
      ('claim_capabilities',               array['claim', 'claim_token']),
      ('claim_launches',                   array['claim', 'claim']),
      ('claim_sessions',                   array['claim', 'claim']),
      ('pending_task_deliveries',          array['claim', 'claim_token']),
      ('fleet_alert_lines',                array['claim', 'claim_token']),
      ('pull_request_settled_heads',       array['pull_request', 'repo', 'number']),
      ('slots',                            array['exclusive']),
      ('controllers',                      array['exclusive']),
      ('daemon_boot',                      array['exclusive']),
      ('dispatch_issue_refills',           array['exclusive']),
      ('project_pauses',                   array['exclusive']),
      ('project_p0_bound_changes',         array['exclusive']),
      ('state_admission_blocks',           array['exclusive']),
      ('design_changes',                   array['exclusive']),
      ('design_history_unread',            array['exclusive']),
      ('design_gate_verdict_boots',        array['exclusive']),
      ('listener_reports',                 array['exclusive'])
        ) v(name, class)
      loop
        execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%s)',
          fenced.name || '_tree_fence', fenced.name, (select string_agg(quote_literal(arg), ', ' order by n)
            from unnest(fenced.class) with ordinality u(arg, n)));
      end loop;
      return;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $fence$;
