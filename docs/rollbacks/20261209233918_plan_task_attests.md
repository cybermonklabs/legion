20261209233918_plan_task_attests, of dispatch://INFRA-6539, adds `plan_tasks.attests`, the tasks that each task's block names in `attests`, empty on every task it finds, and it touches none of the six, so the block holds over it, and it writes no outbox kind check; a rollback to a release before it runs the way back in its own header first, before the way back of every migration below it.

## Rolling back the tasks a task attests

Stop every daemon that uses the database.
Run this way back first, before the way back of every migration below it, the owner's plan (20261117034837_issue_plans) among them.

The block drops `plan_tasks.attests` and deletes this migration's version row.
The release before names each column of `plan_tasks` in every statement it runs, so it reads no row of this column and writes none.
A roll forward adds the column again, empty on every task: a task whose block named `attests` then attests every implementation task that its needs resolve to, until a later version of the plan names its `attests` again.
Where such a task runs, its owner stops it with `stop_task` before that later version, because a change of `attests` is a change of more than the text of a running task.
The block can run twice before a roll forward with no error, also after the way back of 20261117034837_issue_plans has dropped `plan_tasks`.

Run the block with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`:

```sql
begin;
alter table if exists plan_tasks drop column if exists attests;
delete from schema_version where version = 20261209233918;
commit;
```
