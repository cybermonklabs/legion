# 20261224031758_task_preparation_removed

## After the migration commits

A rollback restores the earlier outbox index and puts back the deleted branch-preparation rows, with their saved heads, from the table `task_branch_rows_removed`; it then drops that table.
The migration keeps that table only for the way back, and nothing else reads it.
A store that applied an earlier text of this migration kept no such table; its way back restores the index alone.
Stop every daemon that shares the database before running the way back.
The migration changes no plan row.
An implementer step that the workflow added to a task stays in that task's plan, and the earlier release runs it.
Keep the architect's preparation step in any plan that already uses it.
