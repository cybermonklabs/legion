20261204140411_claim_start_plan_task, of dispatch://INFRA-4113, adds `claims.start_plan_task`, blank on existing claims. The phase-entry rollback does not touch the column. When rolling back past this migration, first drop the column and delete its version row as [Rolling back the task of an unfinished claim start](#rolling-back-the-task-of-an-unfinished-claim-start) describes.

# Rolling back the task of an unfinished claim start

The column keeps the task ID when the supervisor has accepted a start but has not launched the process. The older daemon ignores the column. The way back drops only the task ID; it keeps the saved phase, generation, claim, and any pending delivery.

Stop all daemons that share the database. Run the last paragraph of `20261204140411_claim_start_plan_task.up.sql` in one `psql` session before older migration blocks. Rolling forward adds the column again with blank task IDs. It does not recover IDs removed by a rollback.

```sql
begin;
alter table claims drop column if exists start_plan_task;
delete from schema_version where version = 20261204140411;
commit;
```
