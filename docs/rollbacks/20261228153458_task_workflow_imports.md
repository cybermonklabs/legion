# Rolling back past the release that imports a project's work into Dispatch's task workflow

The migration's header says it carries no way back, and points here for the step to take before a rollback.

Do not roll back a store past `20261228153458_task_workflow_imports` while Dispatch has or may have a project's task workflow work.
Once a project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier release can take it back.
The store's schema rolls back for all of its projects together, so keep the store, with every project in it, on the task release.

In step 1 of [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md), while the daemons still run and before any step deletes a row, run this query on the store:

```sql
select string_agg(distinct w.project, ', ' order by w.project) from (
  select i.project from task_workflow_imports i
    where i.receipt is not null or i.payload ? 'plan' or i.payload ? 'person_wait'
      or i.imported_at is not null and exists (select from issues s where s.key = i.issue and not issues_left_workflow(s.status))
  union select split_part(r.issue, '-', 1) from task_take_requests r
  union select split_part(l.issue, '-', 1) from task_agent_launches l) w;
```

Where it names a project, stop the rollback there.
It names each project that holds one of these:

- an import that Dispatch answered, or whose request the daemon saved with a plan or a wait for a person: Dispatch may have taken it though its answer did not arrive;
- an import that sent nothing, of an issue still in the workflow: its architect can put a plan in Dispatch before the daemon takes any task;
- a take request or a launch of a task: a task begun after the upgrade leaves these and no import.

Where it answers nothing, the rollback may pass this migration.
Its tables stay, as do those of the other migrations that carry no way back.

The way back of `20261228174929_open_check_claims_over` runs the same query and refuses with SQLSTATE `LGW05` where it names a project.
Run it, as step 5 of the runbook says, in the one grouped transaction that the header of `20261228153509_issue_stopped_by` asks for: its refusal then rolls back each way back of the group, and the store stays as it was.

A rollback below `20261222035058_tree_fence` also runs that migration's way back, which drops the fence triggers of these tables; the roll forward makes them again (`20261231045510_task_fence_triggers`).
