# Rolling back Force start decisions

Before you stop the project's daemon, let this release publish the project's pending Force start decisions to Dispatch: the way back deletes the publications still queued, and an earlier release publishes none.
Dispatch can recover those decisions after the request deadline.
Then stop the project's daemon, and keep it stopped until the earlier image is pinned.
Follow [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) to select and run the migration-owned ways back.
The header of [`20261208121431_force_start_decisions.up.sql`](../../packages/daemon/internal/store/migrations/20261208121431_force_start_decisions.up.sql) holds this migration's project-specific SQL and says what it keeps.
Restore this release to process new Force start requests.
