20261125171320_launch_model_totals adds the table `claim_launches` and the column `step_starts.start_totals`, and touches none of the six, so the block holds over it.
A rollback past it first runs the way back of [its own section](../rollback/rolling-back-the-release-that-counts-each-steps-models.md), which drops both and deletes its version row.

A rollback of a store that the release that counts each step's models migrated runs [its way back](../rollback/rolling-back-the-release-that-counts-each-steps-models.md), which deletes the row of 20261125171320, before every other way back of these pages, the one of [`20261127193428_claim_left`](20261127193428_claim_left.md) among them.
