# Giving a later plan version after a rollback

Under the earlier release, a step whose agent was replaced keeps its fresh agent and empty effective key, but loses the key its plan declared.
A later plan version that gives such a running task's text therefore shows its key as changed, even when the document changes only that text.
Its owner stops the task with `stop_task` before giving that version.
The earlier release then takes the changed task as a stopped task rather than refusing a change to a running task.

Use the [migration header](../../packages/daemon/internal/store/migrations/20261211144945_plan_step_declared_key.up.sql) for its way back and the [recorded rollback order](../kubernetes.md#the-ways-back-a-rollback-runs) for where to run it.
Use the [database access procedure](../kubernetes.md#reaching-the-daemons-database-by-hand) for the password-free URL and password file.
