# Rolling back past the release that imports a project's work into Dispatch's task workflow

The migration's header says it carries no way back, and points here for the step to take before a rollback.

Do not roll back a project past `20261228153458_task_workflow_imports`.
Once a project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier release can take it back: keep that project on the task release.

The way back of `20261228174929_open_check_claims_over`, the newest migration with a way back that came with this one, refuses such a rollback with SQLSTATE `LGW05` while `task_workflow_imports` holds an import that Dispatch took (its `imported_at` is set), and names the projects.
It refuses before it changes anything, but the ways back of the migrations that came later have run by then: start the release that the rollback leaves again, as step 5 of [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md) says, and keep the store on it.
The refusal holds the whole store, with every project in it, also the projects that hold no imported work: the store's schema rolls back for all of them together.

A store with no such import rolls back past this migration.
Its tables stay, as do those of the other migrations that carry no way back.
A rollback below `20261222035058_tree_fence` also runs that migration's way back, which drops their fence triggers; the roll forward makes them again ("What stays recorded" in the same runbook).
