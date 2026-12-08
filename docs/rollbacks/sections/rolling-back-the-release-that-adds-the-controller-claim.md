# Rolling back the release that adds the controller claim

Migration `0032_controller_claim` lets a claim name the project's controller without an issue or a tree.
A rollback to a daemon built before daemon-launched controllers were supported needs the delete below if a `controller: daemon` daemon used the database.
Follow **Rolling back the image** in [Daemon-launched controller](../../kubernetes.md#daemon-launched-controller) through its read of the retired claim.
Run this statement only after the required boot retired the controller and released its Sandbox.
Stop the daemon and confirm the read returned exactly one retired row before running the statement.
Use that procedure's `<project>` token and its checks of the delete's result.
Select required ways back with [Which ways back a rollback runs](../README.md#which-ways-back-a-rollback-runs).
Use the [rollback order](../README.md#rollback-order).

Way back of `0032_controller_claim`:
```sql
delete from claims where token = 'legion-<project>-controller';
```

The pending delivery, if any, goes with the claim (`on delete cascade`).
Delete by token, never by role, since several projects' daemons can share the database.
Do not start the earlier release if the read or delete returns anything other than that procedure requires.
