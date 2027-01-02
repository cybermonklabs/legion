# Rolling back past the release that imports a project's work into Dispatch's task workflow

The migration's header says it carries no way back, and points here for the step to take before a rollback.

Do not roll back a project past `20261228153458_task_workflow_imports`.
Once a project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier release can take it back: keep that project on the task release.
`legiond ways-back` refuses, by name and before it writes, each project that rolls back past this migration and has a row in `task_workflow_imports`: an import with Dispatch's receipt, an import prepared with no receipt, which may have been sent and which Dispatch may then hold, or work the upgrade staged for the import.
