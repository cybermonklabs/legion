# Roll back after extra attestation runs

Before you stop the daemon, let each issue generation with an extra attestation run finish. Let each extra start leave the queue. The previous release cannot distinguish these runs from ordinary step runs.

Stop every daemon that writes to the database. Run the [usual way back](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs). If the guard refuses the rollback, restart the current release and let the extra work finish before you try again.

The way back keeps the completed run rows. It removes `auxiliary_read` and clears the migration record. An upgrade adds the column again but does not restore its old values.
