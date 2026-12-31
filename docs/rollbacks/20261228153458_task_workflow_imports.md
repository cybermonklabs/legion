# Rolling back past the release that imports a project's work into Dispatch's task workflow

The migration's header says it carries no way back, and points here for the step to take before a rollback.

Do not roll back a store past `20261228153458_task_workflow_imports` while Dispatch has or may have a project's task workflow work.
Once a project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier release can take it back.
The store's schema rolls back for all of its projects together, so keep the store, with every project in it, on the task release.

Check twice with the `do $way_back$` block from the way back of `20261228174929_open_check_claims_over`, and run only that block.
Check first in step 1 of [the rollback runbook](../kubernetes/the-ways-back-a-rollback-runs.md), while the daemons still run.
Check again in step 2, after every daemon stops and before step 3 deletes any row.
The block reads the database and refuses with SQLSTATE `LGW05` if any project may have task workflow work.
Stop the rollback if the block fails.

The block names each project that holds any of the following.

- An import request with a plan or a wait for a person.
  Dispatch may have taken the request before the daemon received its answer.

- A worker's report that the daemon holds for an import.
  A worker that the upgrade found running can report before the daemon saves its issue's import request.
  The daemon accepts that report and sends it to Dispatch only after the import, so the earlier release never learns of it.

- An issue still in the workflow with no pending import.
  Its architect can put a plan in Dispatch before the daemon takes a task.
  This includes issues recorded after the upgrade and imports that sent nothing.
  Only `done`, `triage` and `icebox` count as outside the workflow.
  While an issue's import is pending, `register_plan` refuses a plan for it with `TASK_IMPORT_PENDING`.
  This covers a task-form plan and a text edit of an owner plan that Dispatch holds from an ordered-step document.
  While the import of a tree's root is pending, it also refuses a plan for each issue of that tree that the daemon has not recorded.
  So `register_plan` sends no plan write to Dispatch while an import that this sign waits for is pending.

- A task take request or launch.
  A task that starts after the upgrade can leave these records without an import.

If the block succeeds, the rollback may pass this migration.
Its tables stay, as do those of the other migrations that carry no way back.

In step 5, run the full way back in the grouped transaction required by `20261228153509_issue_stopped_by`.
If the block refuses there, PostgreSQL rolls back the group.
On an allowed rollback, the full way back removes saved empty imports that hold no receipt, report or continuation.
The next upgrade can then capture a plan the earlier release records for a reopened issue.

A rollback below `20261222035058_tree_fence` also runs that migration's way back, which drops the fence triggers of these tables; the roll forward makes them again (`20261231045510_task_fence_triggers`).
