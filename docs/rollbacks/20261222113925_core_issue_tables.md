# Moving to the release with per-issue obligation tables

The database is the unit of the upgrade. If project daemons share a database, move them together. If each daemon has its own database, move only the daemon that uses the database you are upgrading.

1. Stop every daemon that uses the database. Prevent automatic restarts while the upgrade is in progress.
2. Start one daemon on the new release. Wait for it to migrate the database and finish starting.
3. Start the other daemons on that database on the same new release.

The upgrade rewrites the obligation rows for every project and drops `core_obligation_tables.now`. An earlier daemon cannot run a composed workflow apply on that database. Intake can give up on events that keep failing past its retry window.

To roll back, stop every daemon on the database again. Follow [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) before starting any daemon on the earlier release.
