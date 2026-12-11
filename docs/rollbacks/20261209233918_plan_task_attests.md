20261209233918_plan_task_attests adds `plan_tasks.attests`, the tasks that each task's block names in `attests`, empty on every task it finds, and it touches none of the six, so the block holds over it, and it writes no outbox kind check; a rollback to a release that does not hold it runs the way back in its own header after the ways back of every later release and of `20261210084029_plan_task_reruns`, and before every remaining way back, whatever its migration stamp.

## Rolling back the tasks a task attests

Stop every daemon that uses the database.
Run this way back only where the store recorded this migration and the destination release does not hold it.
The ways back of each release after this one that the destination release does not hold run first, newest release first, as each one's own rollback section orders them, and then the way back of `20261210084029_plan_task_reruns`.
Then run this one, before every remaining way back the destination release needs, whatever its migration stamp, the owner's plan (20261117034837_issue_plans) among them.

The block drops `plan_tasks.attests` and deletes this migration's version row.
The release before names each column of `plan_tasks` in every statement it runs, so it reads no row of this column and writes none.
A roll forward adds the column again, empty on every task: a task whose block named `attests` then attests every implementation task that its needs resolve to, until a later version of the plan names its `attests` again.
Where such a task runs, its owner stops it with `stop_task` before that later version, because a change of `attests` is a change of more than the text of a running task.
The block can run twice before a roll forward with no error, also after the way back of 20261117034837_issue_plans has dropped `plan_tasks`.

Run the block with `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`, using a password-free URL as [Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand) explains:

```sql
begin;
alter table if exists plan_tasks drop column if exists attests;
delete from schema_version where version = 20261209233918;
commit;
```
